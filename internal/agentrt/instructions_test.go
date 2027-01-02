package agentrt

import (
	"strings"
	"testing"
)

func TestEveryRoleHasInstructions(t *testing.T) {
	for _, role := range []Role{Lead, Engineer, Reviewer, Housekeeper} {
		got, err := instructions("../../factory/profiles", role)
		if err != nil || !strings.Contains(got, "read_skill") || !strings.Contains(got, `"$schema"`) {
			t.Errorf("%s: %v", role, err)
		}
	}
}
