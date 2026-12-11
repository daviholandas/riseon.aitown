package main

import (
	"context"
	"strings"
	"testing"
)

func TestExecChildReportsStderrAndDoesNotInheritSecrets(t *testing.T) {
	t.Setenv("HOSTINGER_API_TOKEN", "parent-secret")
	out, err := execChild(context.Background(), []string{"EXTRA=ok"}, "sh", "-c", `echo "$HOSTINGER_API_TOKEN|$EXTRA"; echo reason-here >&2; exit 3`)
	if err == nil || !strings.Contains(err.Error(), "reason-here") {
		t.Fatalf("stderr must reach the error, got %v", err)
	}
	if strings.Contains(out, "parent-secret") {
		t.Fatal("the child inherited a variable the action did not pass")
	}
	if !strings.Contains(out, "|ok") {
		t.Fatalf("explicit additions must reach the child, got %q", out)
	}
}

func TestExecChildHandlesVeryLongSingleLine(t *testing.T) {
	out, err := execChild(context.Background(), nil, "sh", "-c", `head -c 200000 /dev/zero | tr '\0' 'a'`)
	if err != nil || len(out) != 200000 {
		t.Fatalf("long single-line output: len=%d err=%v", len(out), err)
	}
}

func TestSetupEnvWorksOnFirstRunWithoutConfigFile(t *testing.T) {
	dir := t.TempDir()
	old := flagConfig
	flagConfig = dir + "/missing/config.yaml"
	defer func() { flagConfig = old }()
	env, st, err := setupEnv()
	if err != nil {
		t.Fatalf("first run must not fail without a config file: %v", err)
	}
	if env.Config.Domain == "" || env.ConfigPath != flagConfig || len(st.Completed) != 0 {
		t.Fatalf("unexpected first-run env: %+v %+v", env, st)
	}
}
