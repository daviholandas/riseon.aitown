package sandboxbroker

// Minimal fixture mirroring the housekeeper profile markers asserted by `aitown security audit --static`.
import (
	"encoding/json"
	"net/http"
)

var housekeeperEnvAllowlist = map[string]bool{
	"HOUSEKEEPER_API_URL":          true,
	"HOUSEKEEPER_AGENT_TOKEN":      true,
	"HOUSEKEEPER_FORGE_TOKEN":      true,
	"HOUSEKEEPER_FORGE_REPO":       true,
	"HOUSEKEEPER_MINIMAX_BASE_URL": true,
	"HOUSEKEEPER_ZAI_BASE_URL":     true,
	"HOUSEKEEPER_MODEL":            true,
	"HOUSEKEEPER_FALLBACK_MODEL":   true,
}

type HousekeeperPolicy struct {
	Image    string
	Runtime  string
	Network  string
	PinHosts []string
}

type HousekeeperRunRequest struct {
	RunID    string            `json:"run_id"`
	DefectID string            `json:"defect_id"`
	Env      map[string]string `json:"env"`
}

type HousekeeperSpec struct {
	Runtime string
	Network string
}

func DefaultHousekeeperPolicy() HousekeeperPolicy {
	return HousekeeperPolicy{
		Runtime:  "runsc",
		Network:  "aitown-housekeeper-net",
		PinHosts: []string{"aitown-housekeeper-egress-proxy", "aitown-housekeeper-api", "aitown-housekeeper-gateway"},
	}
}

func (p HousekeeperPolicy) ValidateRun(req HousekeeperRunRequest) (HousekeeperSpec, error) {
	if rt := p.Runtime; rt != "runsc" {
		return HousekeeperSpec{}, nil
	}
	_, err := p.buildEnv(req.Env)
	return HousekeeperSpec{Runtime: "runsc", Network: p.Network}, err
}

func (p HousekeeperPolicy) buildEnv(reqEnv map[string]string) ([]string, error) {
	for k := range reqEnv {
		if !housekeeperEnvAllowlist[k] || secretEnvRegexp.MatchString(k) {
			return nil, nil
		}
	}
	return nil, nil
}

func (s *HousekeeperServer) handleRuns(w http.ResponseWriter, r *http.Request) {
	var req HousekeeperRunRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	_ = dec.Decode(&req)
}
