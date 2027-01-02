package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestHousekeeperPaths(t *testing.T) {
	for _, name := range []string{
		"internal/dispatch/workflow.go", "internal/agentrt/run.go", "nodes/bright/watchdog/check.go", "web/dashboard/js/app.js",
		"docs/v2/dispatcher.md", "nodes/bright/images/hermes/dispatcher-runner.py", "cmd/dispatcher/main.go",
	} {
		if reason := hkRefusedPath(name); reason != "" {
			t.Errorf("%s refused: %s", name, reason)
		}
	}
	for _, name := range []string{
		".github/workflows/validate.yml", ".sops.yaml", "CODEOWNERS", "AGENTS.md", "docs/AGENTS.md", "web/dashboard/.env", "go.mod", "Makefile",
		"security/images.lock.yaml", "secrets/examples/a.yaml", "terraform/main.tf", "scripts/validate.sh", "watchdog/worker/src/index.js",
		"nodes/handover/deployer/signature.go", "ansible/roles/nftables/tasks/main.yml", "nodes/bright/ansible/tasks/factory.yml",
		"nodes/bright/dispatcher/egress-allowlist.yaml", "nodes/bright/agents/egress-allowlists/codex.yaml", "nodes/bright/compose.factory.yaml",
		"nodes/bright/images/dispatcher/Dockerfile", "nodes/bright/images/agent-pi/guard.js", "nodes/bright/images/hermes/requirements.txt",
		"nodes/bright/images/hermes/harden-factory-tools.py", "cmd/sandbox-broker/main.go", "cmd/credential-gateway/main.go",
		"internal/egressproxy/policy.go", "internal/sshx/sshx.go", "internal/agentrt/sandbox/tools.go", "internal/agentrt/redact.go",
		"internal/agentrt/connector/pi/pi.go", "internal/agentrt/login.go", "internal/dispatch/security_test.go", "internal/dispatch/http.go",
		"internal/dispatch/worktree.go", "internal/dispatch/service.go", "internal/dispatch/github.go", "internal/dispatch/housekeeper.go",
		"internal/dispatch/housekeeper_publish.go", "internal/dispatch/health_feed.go", "factory/profiles/housekeeper/SOUL.md",
		"factory/schemas/housekeeper.schema.json", "factory/profiles/reviewer/SOUL.md", "docs/v2/housekeeper.md", "tests/bright/compose_test.go",
		"Internal/dispatch/a.go", "internal/dispatch/../../go.mod", "docs/a b.md", "docs/x.pem", "internal/newthing.go", "newdir/a.go",
	} {
		if hkRefusedPath(name) == "" {
			t.Errorf("%s allowed", name)
		}
	}
}

// Every file the rules protect by name exists, so that a rename does not quietly free it.
func TestHousekeeperRefusedFilesExist(t *testing.T) {
	for _, name := range hkRefusedFiles {
		if _, err := os.Stat(filepath.Join("..", "..", name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHousekeeperChangeRules(t *testing.T) {
	private := hkPrivate{domains: []string{"internal.corp"}, names: []string{"acme/shop", "shop"}}
	many := map[string]string{}
	for i := range hkMaxFiles + 1 {
		many["docs/f"+strings.Repeat("x", i+1)] = "a\n"
	}
	write := func(files map[string]string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			for name, body := range files {
				writeTest(t, dir, name, body)
			}
		}
	}
	text := func(body string) func(*testing.T, string) { return write(map[string]string{"docs/new.md": body}) }
	for name, c := range map[string]struct {
		change func(*testing.T, string)
		want   string
	}{
		"allowed":         {text("a plain line with 127.0.0.1, 10.0.0.1 and a@example.com\n"), ""},
		"code with token": {write(map[string]string{"internal/dispatch/a.go": "token := g.token(ctx)\n"}), ""},
		"literal secret":  {write(map[string]string{"internal/dispatch/a.go": `apiKey := "` + strings.Repeat("a1", 6) + "\"\n"}), "credencial"},
		"symlink": {func(t *testing.T, dir string) {
			if err := os.Symlink("/etc/passwd", filepath.Join(dir, "docs/link")); err != nil {
				t.Fatal(err)
			}
		}, "arquivo comum"},
		"submodule": {func(t *testing.T, dir string) {
			testGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",docs/sub")
		}, "arquivo comum"},
		"mode": {func(t *testing.T, dir string) {
			if err := os.Chmod(filepath.Join(dir, "docs/old.md"), 0700); err != nil {
				t.Fatal(err)
			}
		}, "permissões"},
		"delete":         {func(t *testing.T, dir string) { testGit(t, dir, "rm", "-q", "docs/old.md") }, "apaga"},
		"binary":         {text("a\x00b"), "binário"},
		"not utf-8":      {text("a\xffb"), "binário"},
		"too many":       {write(many), "arquivos"},
		"too long":       {text(strings.Repeat("a\n", hkMaxLines+1)), "linhas"},
		"too large":      {text(strings.Repeat(strings.Repeat("ab ", 300)+"\n", 60)), "grande"},
		"long line":      {text(strings.Repeat("ab ", 400) + "\n"), "longa"},
		"bidi":           {text("if admin\u202e {\n"), "invisíveis"},
		"zero width":     {text("pass\u200bword\n"), "invisíveis"},
		"blob":           {text(strings.Repeat("QUJD", 30) + "\n"), "credencial"},
		"pem":            {text("-----BEGIN PRIVATE KEY-----\n"), "credencial"},
		"domain":         {text("https://api.INTERNAL.corp/x\n"), "domínio"},
		"project":        {text("the Shop build\n"), "projeto"},
		"tailnet":        {text("100.64.0.1\n"), "IP"},
		"public ipv4":    {text("8.8.8.8\n"), "IP"},
		"public ipv6":    {text("2a01:4f8::1\n"), "IP"},
		"mapped":         {text("::ffff:8.8.4.4\n"), "IP"},
		"tailnet ipv6":   {text("fd7a:115c:a1e0::1\n"), "IP"},
		"e-mail":         {text("someone@corp.io\n"), "e-mail"},
		"home":           {text("/Users/maria/code\n"), "diretório"},
		"looks like +++": {write(map[string]string{"docs/old.md": "keep\n++ someone@corp.io\n"}), "e-mail"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			testGit(t, dir, "init", "-b", "main")
			writeTest(t, dir, "docs/old.md", "keep\n")
			testGit(t, dir, "add", ".")
			testGit(t, dir, "commit", "-m", "base")
			parent := testGit(t, dir, "rev-parse", "HEAD")
			c.change(t, dir)
			if name != "submodule" {
				testGit(t, dir, "add", "-A")
			}
			testGit(t, dir, "commit", "-m", "change")
			_, reason, err := hkCheckChange(context.Background(), checkout{private: dir}, parent, testGit(t, dir, "rev-parse", "HEAD"), private)
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "" && reason != "" || c.want != "" && !strings.Contains(reason, c.want) {
				t.Fatalf("reason %q, want %q", reason, c.want)
			}
		})
	}
}

func TestHousekeeperPrivateNames(t *testing.T) {
	s := &Service{cfg: Config{Origin: "https://factory.lab.corp.io", MetricsURL: "http://100.90.0.5:9090", NotifyURL: "http://notify-gateway:8080/x",
		FactoryRepo: factoryRepo, AppBot: "acme-factory[bot]"}, state: &stateFile{},
		projects: map[string]Project{"acme/shop": {Repo: "acme/shop", DeployRepo: "acme/deploy-prod", ProductionURL: "https://www.shop.com.br"}}}
	p := s.hkPrivateLocked()
	for _, text := range []string{"lab.corp.io", "git.lab.corp.io", "100.90.0.5", "see acme/shop", "the shop", "deploy-prod", "acme-factory", "www.shop.com.br", "shop.com.br"} {
		if p.find(text) == "" {
			t.Errorf("%q passed", text)
		}
		if out := p.redact("x " + text + " y"); p.find(out) != "" {
			t.Errorf("%q redacted to %q", text, out)
		}
	}
	// The factory's own names and the services of the Compose files are public.
	for _, text := range []string{"octo-org/factory", "notify-gateway", "workshops", "com.br"} {
		if what := p.find(text); what != "" {
			t.Errorf("%q: %s", text, what)
		}
	}
}

func TestHousekeeperPullTextIsInert(t *testing.T) {
	title, body := hkPullText("service-down", "abc", hkDiagnosis{Confidence: "high", Cause: "~~~\n@team fixes #1\n```", FixSummary: "x"}, []string{"docs/a.md"})
	if strings.Contains(title, "@") || strings.Count(body, "~~~") != 4 || strings.Contains(body, "```") {
		t.Fatalf("%s\n%s", title, body)
	}
}

// Every code the watchdog of the factory server can write has words for the owner.
func TestHousekeeperTitlesCoverTheWatchdog(t *testing.T) {
	source, err := os.ReadFile("../../nodes/bright/watchdog/check.go")
	if err != nil {
		t.Fatal(err)
	}
	codes := regexp.MustCompile(`Code(?:: *| *= *)"([a-z-]+)"`).FindAllStringSubmatch(string(source), -1)
	if len(codes) < 10 {
		t.Fatalf("found only %d codes", len(codes))
	}
	for _, code := range codes {
		if hkProblemText[code[1]] == "" {
			t.Errorf("%q has no text", code[1])
		}
	}
	if got := hkTitle(hkKindHealth, "container-stopped", "hermes"); got != "hermes parou" {
		t.Errorf("title = %q", got)
	}
}
