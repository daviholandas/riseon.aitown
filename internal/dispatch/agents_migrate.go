package dispatch

import (
	"bytes"
	"encoding/json"
	"strings"
)

// pi replaced omp (ADR-0017). State saved before that names omp; it is read as pi, and written so from the next
// save on.
const cliBeforePi = "omp"

// readAsPi renames omp in a saved JSON file: the "cli" of every choice of agent and the keys of the agent holds. The
// runs of the history keep the name of the agent that did them. Anything that cannot be read is returned as it is,
// for the caller to refuse.
func readAsPi(raw []byte) []byte {
	if !bytes.Contains(raw, []byte(`"`+cliBeforePi)) {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if dec.Decode(&value) != nil {
		return raw
	}
	renameCLI(value)
	out, err := json.Marshal(value)
	if err != nil {
		return raw
	}
	return out
}

func renameCLI(value any) {
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			renameCLI(item)
		}
	case map[string]any:
		for key, item := range v {
			switch {
			case key == "Runs" || key == "PastRuns":
			case key == "cli" && item == cliBeforePi:
				v[key] = cliPi
			case key == "AgentHolds":
				holds, ok := item.(map[string]any)
				if !ok {
					continue
				}
				for name, hold := range holds {
					if rest, old := strings.CutPrefix(name, cliBeforePi+"/"); old {
						delete(holds, name)
						holds[cliPi+"/"+rest] = hold
					}
				}
			default:
				renameCLI(item)
			}
		}
	}
}
