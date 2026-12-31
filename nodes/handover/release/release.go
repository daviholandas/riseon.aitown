// Package release holds the small rules shared between the Handover deployer and the watchdog.
package release

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
)

// Name is the allowed pattern for Handover application and service names.
var Name = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// Services returns the services of a rendered release directory; true marks a one-shot
// service that another service waits to see completed successfully.
func Services(dir string) (map[string]bool, error) {
	var project struct {
		Services map[string]struct {
			DependsOn map[string]struct{ Condition string } `json:"depends_on"`
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "compose.json"))
	if err == nil {
		err = json.Unmarshal(raw, &project)
	}
	oneShot := map[string]bool{}
	for n := range project.Services {
		oneShot[n] = oneShot[n]
		for dep, d := range project.Services[n].DependsOn {
			oneShot[dep] = oneShot[dep] || d.Condition == "service_completed_successfully"
		}
	}
	return oneShot, err
}
