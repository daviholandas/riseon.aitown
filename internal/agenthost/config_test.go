package agenthost

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestExampleConfigs(t *testing.T) {
	files, err := filepath.Glob("testdata/*.json")
	if err != nil || len(files) != 4 {
		t.Fatalf("examples: %v %v", files, err)
	}
	for _, file := range files {
		if _, err := LoadConfig(file); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
}

func TestConfigNeedsAWayToKnowTheLogin(t *testing.T) {
	for name, body := range map[string]string{
		"neither": `{"program":"/bin/true","max_processes":1}`,
		"both":    `{"program":"/bin/true","max_processes":1,"no_login":true,"login":["/bin/true"]}`,
	} {
		path := filepath.Join(t.TempDir(), "agent.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHomeOfACLIWithoutLoginIsTheRun(t *testing.T) {
	cfg, err := LoadConfig("testdata/omp.json")
	if err != nil {
		t.Fatal(err)
	}
	env, err := environment(cfg, nil, "/run/agent/work/run-1")
	if err != nil || !slices.Contains(env, "HOME=/run/agent/work/run-1") {
		t.Fatalf("environment %v %v", env, err)
	}
	if _, err := environment(cfg, map[string]string{"HOME": "/home/agent"}, "/run/agent/work/run-1"); err == nil {
		t.Fatal("a request changed HOME")
	}
}
