package security

import (
	"strings"
	"testing"
)

func TestAuditStaticWoodpeckerActivateRoute(t *testing.T) {
	const (
		file  = "hub/credential-gateway/routes.yaml"
		id    = "sec-hub-hermes-credential-boundary"
		block = "    methods: [POST]\n    tailnet: true\n    paths: [/activate]\n"
	)
	if ids := failedIDs(AuditStatic(copyFixture(t))); len(ids) != 0 {
		t.Fatalf("valid activation route must pass, failed: %v", ids)
	}
	for name, e := range map[string]edit{
		"org env removed": {old: "    woodpecker_activate:\n      organization_env: AITOWN_WOODPECKER_ACTIVATE_ORG\n", new: ""},
		"other org env":   {old: "organization_env: AITOWN_WOODPECKER_ACTIVATE_ORG", new: "organization_env: ANY_ORG"},
		"method GET":      {old: block, new: strings.Replace(block, "[POST]", "[GET]", 1)},
		"widened paths":   {old: block, new: strings.Replace(block, "[/activate]", "[/activate, /api/repos]", 1)},
		"tailnet dropped": {old: block, new: strings.Replace(block, "    tailnet: true\n", "", 1)},
		"hosts added":     {old: block, new: block + "    hosts: [aitown-woodpecker]\n"},
		"other route activates": {old: "  - name: woodpecker-activate\n",
			new: "  - name: woodpecker-other\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := copyFixture(t)
			e.file = file
			applyEdit(t, dir, e)
			if got := strings.Join(failedIDs(AuditStatic(dir)), ","); got != id {
				t.Fatalf("expected %s to fail, got %q", id, got)
			}
		})
	}
}
