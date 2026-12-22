// Package sandboxbase holds the behaviour tests for the worker sandbox image definition in this directory.
// They run the scripts the Dockerfile installs, so a change to the image is caught before it is built.
package sandboxbase

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const helperMarker = "RUN cat <<'EOF' > /usr/local/bin/aitown-git-credential"

// credentialHelper returns the exact script the Dockerfile writes to /usr/local/bin/aitown-git-credential.
func credentialHelper(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	lines := strings.Split(string(raw), "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == helperMarker {
			start = i + 1
			break
		}
	}
	if start < 0 {
		t.Fatalf("Dockerfile no longer installs the credential helper (%q not found)", helperMarker)
	}
	var body []string
	for _, line := range lines[start:] {
		if strings.TrimSpace(line) == "EOF" {
			return strings.Join(body, "\n") + "\n"
		}
		body = append(body, line)
	}
	t.Fatal("credential helper heredoc is not terminated by EOF")
	return ""
}

// runHelper feeds one git credential request to the helper and returns its stdout and stderr.
func runHelper(t *testing.T, op string, request string, env map[string]string) (string, string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is unavailable; sandbox credential helper behaviour not verified")
	}
	script := filepath.Join(t.TempDir(), "aitown-git-credential")
	if err := os.WriteFile(script, []byte(credentialHelper(t)), 0o755); err != nil {
		t.Fatalf("write helper: %v", err)
	}
	cmd := exec.Command(bash, script, op)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, "HOME="+t.TempDir())
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin = strings.NewReader(request)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("helper %s exited with %v (stderr: %s)", op, err, stderr.String())
	}
	if strings.Contains(stderr.String(), env["AITOWN_FORGE_TOKEN"]) && env["AITOWN_FORGE_TOKEN"] != "" {
		t.Fatalf("helper leaked the forge token on stderr: %s", stderr.String())
	}
	if strings.Contains(stderr.String(), env["GITHUB_TOKEN"]) && env["GITHUB_TOKEN"] != "" {
		t.Fatalf("helper leaked the GitHub token on stderr: %s", stderr.String())
	}
	return stdout.String(), stderr.String()
}

func request(proto, host string) string {
	return "protocol=" + proto + "\nhost=" + host + "\n\n"
}

func TestCredentialHelperServesTheForgeRoleToken(t *testing.T) {
	for _, tc := range []struct {
		name      string
		forgeURL  string
		remote    string
		wantCreds bool
	}{
		{name: "forge host", forgeURL: "https://forge.example.com", remote: "forge.example.com", wantCreds: true},
		{name: "forge host with trailing slash", forgeURL: "https://forge.example.com/", remote: "forge.example.com", wantCreds: true},
		{name: "forge host case insensitive", forgeURL: "https://Forge.Example.COM", remote: "forge.example.com", wantCreds: true},
		{name: "remote carries the default port", forgeURL: "https://forge.example.com", remote: "forge.example.com:443", wantCreds: true},
		{name: "configured URL carries a port", forgeURL: "https://forge.example.com:3000", remote: "forge.example.com:3000", wantCreds: true},
		{name: "other host", forgeURL: "https://forge.example.com", remote: "git.example.com", wantCreds: false},
		{name: "other host on the same domain", forgeURL: "https://forge.example.com", remote: "forge.example.com.evil.test", wantCreds: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := runHelper(t, "get", request("https", tc.remote), map[string]string{
				"AITOWN_FORGEJO_URL": tc.forgeURL,
				"AITOWN_FORGE_TOKEN": "fj-engineer-write",
			})
			if tc.wantCreds {
				if want := "username=x-access-token\npassword=fj-engineer-write\n"; stdout != want {
					t.Fatalf("stdout = %q, want %q (stderr: %s)", stdout, want, stderr)
				}
				if stderr != "" {
					t.Fatalf("stderr = %q, want empty", stderr)
				}
				return
			}
			if stdout != "" {
				t.Fatalf("stdout = %q, want no credential for a foreign host", stdout)
			}
			// A silent decline is what made git fall back to a /dev/tty prompt no sandbox can answer.
			if !strings.Contains(stderr, "aitown-git-credential: no credential for "+tc.remote) {
				t.Fatalf("stderr = %q, want a diagnostic naming the declined host", stderr)
			}
		})
	}
}

func TestCredentialHelperExplainsEveryDecline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request string
		env     map[string]string
		want    string
	}{
		{
			name:    "token missing",
			request: request("https", "forge.example.com"),
			env:     map[string]string{"AITOWN_FORGEJO_URL": "https://forge.example.com"},
			want:    "AITOWN_FORGE_TOKEN is empty",
		},
		{
			name:    "forge URL missing",
			request: request("https", "forge.example.com"),
			env:     map[string]string{"AITOWN_FORGE_TOKEN": "fj-engineer-write"},
			want:    "AITOWN_FORGEJO_URL is empty",
		},
		{
			name:    "non-https remote",
			request: request("http", "forge.example.com"),
			env:     map[string]string{"AITOWN_FORGEJO_URL": "https://forge.example.com", "AITOWN_FORGE_TOKEN": "fj-engineer-write"},
			want:    "only https remotes are authenticated",
		},
		{
			name:    "github without a token",
			request: request("https", "github.com"),
			env:     map[string]string{"AITOWN_FORGEJO_URL": "https://forge.example.com", "AITOWN_FORGE_TOKEN": "fj-engineer-write"},
			want:    "GITHUB_TOKEN is empty",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := runHelper(t, "get", tc.request, tc.env)
			if stdout != "" {
				t.Fatalf("stdout = %q, want no credential", stdout)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("stderr = %q, want it to explain %q", stderr, tc.want)
			}
		})
	}
}

func TestCredentialHelperServesTheGitHubToken(t *testing.T) {
	stdout, stderr := runHelper(t, "get", request("https", "github.com"), map[string]string{
		"AITOWN_FORGEJO_URL": "https://forge.example.com",
		"AITOWN_FORGE_TOKEN": "fj-engineer-write",
		"GITHUB_TOKEN":       "gh-engineer-write",
	})
	if want := "username=x-access-token\npassword=gh-engineer-write\n"; stdout != want {
		t.Fatalf("stdout = %q, want %q (stderr: %s)", stdout, want, stderr)
	}
}

func TestCredentialHelperIgnoresStoreAndErase(t *testing.T) {
	for _, op := range []string{"store", "erase"} {
		stdout, stderr := runHelper(t, op, request("https", "forge.example.com"), map[string]string{
			"AITOWN_FORGEJO_URL": "https://forge.example.com",
			"AITOWN_FORGE_TOKEN": "fj-engineer-write",
		})
		if stdout != "" || stderr != "" {
			t.Fatalf("%s: stdout = %q, stderr = %q, want both empty", op, stdout, stderr)
		}
	}
}

// A broker exec has no TTY, so an interactive credential prompt can only fail with a misleading
// "No such device or address" that hides the real authentication failure.
func TestSandboxImageDisablesInteractiveGitPrompts(t *testing.T) {
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	if !strings.Contains(string(raw), "GIT_TERMINAL_PROMPT=0") {
		t.Fatal("sandbox image no longer sets GIT_TERMINAL_PROMPT=0")
	}
}
