package sandboxbroker

import (
	"strings"
	"testing"
)

// The sandbox environment has to carry what the build tools need and cannot work out for themselves: the JVM
// ignores HTTP_PROXY, and the build temporaries must not land in the 256 MiB /home/agent tmpfs.
func TestSandboxEnvironmentCarriesJVMProxyAndDiskCache(t *testing.T) {
	p := DefaultPolicy()
	p.EgressProxyURL = "http://aitown-sandbox-egress-proxy:3128"
	p.NoProxy = "localhost,127.0.0.1"
	spec, err := p.ValidateAndBuild(CreateRequest{TaskID: "env"})
	if err != nil {
		t.Fatalf("ValidateAndBuild: %v", err)
	}
	env := map[string]string{}
	for _, entry := range spec.Env {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	jvm := env["JAVA_TOOL_OPTIONS"]
	if jvm == "" {
		t.Fatal("JAVA_TOOL_OPTIONS is missing: no JVM build tool would reach a registry")
	}
	for _, want := range []string{
		"-Dhttp.proxyHost=aitown-sandbox-egress-proxy", "-Dhttp.proxyPort=3128",
		"-Dhttps.proxyHost=aitown-sandbox-egress-proxy", "-Dhttps.proxyPort=3128",
		"-Dhttp.nonProxyHosts=localhost|127.0.0.1",
	} {
		if !strings.Contains(jvm, want) {
			t.Errorf("JAVA_TOOL_OPTIONS %q lacks %q", jvm, want)
		}
	}
	if got := env["GOTMPDIR"]; got != CacheDir {
		t.Errorf("GOTMPDIR = %q, want %q (the /home/agent tmpfs is charged to the sandbox)", got, CacheDir)
	}
	if got := env["HTTP_PROXY"]; got != p.EgressProxyURL {
		t.Errorf("HTTP_PROXY = %q, want %q", got, p.EgressProxyURL)
	}
}

func TestSandboxEnvironmentWithoutProxyHasNoProxyProperties(t *testing.T) {
	p := DefaultPolicy()
	p.EgressProxyURL = ""
	p.NoProxy = ""
	spec, err := p.ValidateAndBuild(CreateRequest{TaskID: "env"})
	if err != nil {
		t.Fatalf("ValidateAndBuild: %v", err)
	}
	for _, entry := range spec.Env {
		if strings.HasPrefix(entry, "JAVA_TOOL_OPTIONS=") && strings.Contains(entry, "proxyHost") {
			t.Fatalf("a sandbox without a proxy got proxy properties: %s", entry)
		}
	}
}
