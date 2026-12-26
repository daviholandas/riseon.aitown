package secrets

import (
	"strings"
	"testing"
)

func TestHermesGatewayEnvWoodpeckerActivate(t *testing.T) {
	const (
		header = "apiVersion: v1\nkind: Secret\nstringData:\n  ANTHROPIC_API_KEY: anthropic-real-key\n"
		token  = "  AITOWN_WOODPECKER_ADMIN_TOKEN: admin-real-token\n"
		org    = "  AITOWN_WOODPECKER_ACTIVATE_ORG: example-org\n"
	)

	env, err := HermesGatewayEnv(header)
	if err != nil {
		t.Fatalf("both unset: %v", err)
	}
	if strings.Contains(env, "AITOWN_WOODPECKER_ACTIVATE") {
		t.Fatalf("unconfigured activation must emit nothing:\n%s", env)
	}

	for missing, raw := range map[string]string{woodpeckerActivateOrgKey: header + token, woodpeckerAdminTokenKey: header + org} {
		_, err := HermesGatewayEnv(raw)
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("partial group must name %s, got %v", missing, err)
		}
		if strings.Contains(err.Error(), "admin-real-token") || strings.Contains(err.Error(), "example-org") {
			t.Fatalf("error echoes a value: %v", err)
		}
	}

	env, err = HermesGatewayEnv(header + token + org)
	if err != nil {
		t.Fatalf("both set: %v", err)
	}
	if !strings.Contains(env, "AITOWN_WOODPECKER_ACTIVATE_GATEWAY_URL="+formatDotenvValue(CredentialGatewayURL+"/woodpecker-activate")+"\n") {
		t.Fatalf("activation URL missing:\n%s", env)
	}
	for _, leak := range []string{"admin-real-token", "example-org", woodpeckerAdminTokenKey, woodpeckerActivateOrgKey} {
		if strings.Contains(env, leak) {
			t.Fatalf("Hermes env leaks %q:\n%s", leak, env)
		}
	}

	for _, name := range GatewayCredentialNames() {
		if _, ok := woodpeckerActivateBindings[name]; ok {
			t.Fatalf("%s must not be a prompted gateway credential", name)
		}
	}
}
