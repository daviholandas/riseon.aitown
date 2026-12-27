package security

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestWoodpeckerCatalog(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", catalogFile))
	if err != nil {
		t.Fatal(err)
	}
	valid := string(raw)
	// check writes content (when non-empty) as the catalog of a scratch repo and audits it.
	check := func(t *testing.T, content string) []string {
		t.Helper()
		dir := t.TempDir()
		if content != "" {
			path := filepath.Join(dir, catalogFile)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return checkWoodpeckerCatalog(repo{dir: dir})
	}

	if problems := check(t, valid); len(problems) != 0 {
		t.Fatalf("valid catalog rejected: %v", problems)
	}
	if problems := check(t, ""); len(problems) == 0 {
		t.Fatal("missing catalog.yaml accepted")
	}

	// Each case replaces the first occurrence of old, which belongs to the postgres service or the first runtime.
	for _, tc := range []struct{ name, old, new, want string }{
		{"unpinned image", `(mcr\.microsoft\.com/dotnet/sdk:[^@\s]+)@sha256:[0-9a-f]{64}`, `${1}`, "not pinned"},
		{"runAsUser zero", "runAsUser: 70", "runAsUser: 0", "runAsUser"},
		{"runAsUser string", "runAsUser: 70", `runAsUser: "70"`, "runAsUser"},
		{"runAsNonRoot false", "runAsNonRoot: true", "runAsNonRoot: false", "runAsNonRoot"},
		{"seccomp wrong", "type: RuntimeDefault", "type: Unconfined", "seccompProfile"},
		{"seccomp missing", "          seccompProfile:\n            type: RuntimeDefault\n", "", "seccompProfile"},
		{"privileged", "runAsNonRoot: true", "runAsNonRoot: true\n          privileged: true", "privileged"},
		{"privileged in recipe", "    services:\n      - name: redis\n", "    services:\n      - name: redis\n        privileged: true\n", "privileged"},
		{"second document", "schema_version: 1", "schema_version: 1\n---\nprivileged: true", "one YAML document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "unpinned image" {
				re := regexp.MustCompile(tc.old)
				if !re.MatchString(valid) {
					t.Fatalf("mutation regex %q not found", tc.old)
				}
				problems := check(t, re.ReplaceAllString(valid, tc.new))
				if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
					t.Fatalf("expected a %q problem, got %v", tc.want, problems)
				}
				return
			}
			if !strings.Contains(valid, tc.old) {
				t.Fatalf("mutation anchor %q not found", tc.old)
			}
			problems := check(t, strings.Replace(valid, tc.old, tc.new, 1))
			if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Fatalf("expected a %q problem, got %v", tc.want, problems)
			}
		})
	}
}

func TestIsStatusOnlyContinueWhen(t *testing.T) {
	for _, tc := range []struct {
		when string
		want bool
	}{
		{"status: [success, failure]", true},
		{"status: [failure, success]", true},
		{"- status: [success, failure]", true},
		{"- status: [failure, success]", true},
		{"event: push", false},
		{"branch: main", false},
		{"path: src/**", false},
		{"status: [failure]", false},
		{"status: [success]", false},
		{"status: [success, success]", false},
		{"status: [success, failure, changed]", false},
		{"status: success", false},
		{"{}", false},
		{"[]", false},
		{"{status: [success, failure], event: push}", false},
		{"{status: [success, failure], evaluate: 'false'}", false},
		{"[{status: [success, failure]}, {event: push}]", false},
	} {
		var when any
		if err := yaml.Unmarshal([]byte(tc.when), &when); err != nil {
			t.Fatalf("%q: %v", tc.when, err)
		}
		if got := isStatusOnlyContinueWhen(when); got != tc.want {
			t.Errorf("isStatusOnlyContinueWhen(%q) = %v, want %v", tc.when, got, tc.want)
		}
	}
}
