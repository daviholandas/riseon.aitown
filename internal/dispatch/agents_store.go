package dispatch

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// agents.json holds the owner's choices for the agent runtime. models.json, the choices of the Hermes-only
// dispatcher, is only read: a role without a choice here takes it over, and turning the runtime off goes back
// to it unchanged.
const agentsFileName = "agents.json"

type storedAgents struct {
	// Entries is empty when the owner restored the default of the role.
	Entries []AgentEntry `json:"entries,omitempty"`
	// GoodAt stays beside AgentEntry so AgentEntry remains comparable. Keyed by entryKey.
	GoodAt    map[string][]string `json:"good_at,omitempty"`
	Version   int                 `json:"version"`
	ChangedAt *time.Time          `json:"changed_at,omitempty"`
}

type agentsDisk struct {
	Roles map[string]storedAgents `json:"roles"`
}

type agentStore struct {
	dir     string
	mu      sync.Mutex
	data    agentsDisk
	warning string
	tests   rateGate
}

func openAgentStore(dir string) *agentStore {
	st := &agentStore{dir: dir, data: agentsDisk{Roles: map[string]storedAgents{}},
		tests: rateGate{minGap: 5 * time.Second, max: 6, window: 2 * time.Minute}}
	raw, err := os.ReadFile(filepath.Join(dir, agentsFileName))
	if errors.Is(err, os.ErrNotExist) {
		return st
	}
	var loaded agentsDisk
	if err == nil {
		err = json.Unmarshal(readAsPi(raw), &loaded)
	}
	if err != nil || loaded.Roles == nil {
		st.warning = "Não foi possível ler a escolha de agentes salva; usando o padrão."
		slog.Warn("dispatcher could not read agents file, using defaults", "error", err)
		return st
	}
	var bad []string
	for role, entry := range loaded.Roles {
		if !slices.Contains(agentRoles, role) {
			continue
		}
		if len(entry.Entries) > 0 {
			if err := ValidateAgentChain(role, entry.Entries); err != nil {
				bad = append(bad, agentRoleLabel(role))
				slog.Warn("dispatcher ignored invalid stored agent choice", "role", role, "reason", err.Error())
				entry.Entries, entry.GoodAt, entry.ChangedAt = nil, nil, nil
			}
		}
		if len(entry.GoodAt) > 0 {
			clean := map[string][]string{}
			for k, labels := range entry.GoodAt {
				if err := ValidateGoodAt(labels); err != nil {
					slog.Warn("dispatcher ignored invalid stored good_at", "role", role, "entry", k, "reason", err.Error())
					continue
				}
				if norm := normalizeGoodAt(labels); len(norm) > 0 {
					clean[k] = norm
				}
			}
			if len(clean) > 0 {
				entry.GoodAt = clean
			} else {
				entry.GoodAt = nil
			}
		}
		st.data.Roles[role] = entry
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		st.warning = "A escolha salva de " + strings.Join(bad, ", ") + " era inválida e voltou para o padrão."
	}
	return st
}

// migrateModels turns the models an owner chose for Hermes into agent entries, keeping provider, model and
// order. A Claude or Codex subscription becomes the CLI that holds that login now, except the Lead's Codex one:
// the Lead is Hermes, which still serves it. The others stay in Hermes.
func migrateModels(role string, models []ModelEntry) []AgentEntry {
	var out []AgentEntry
	for _, m := range models {
		var e AgentEntry
		switch {
		case vendorName(m.Provider) == "anthropic":
			e = AgentEntry{cliClaude, "anthropic", m.Model}
		case vendorName(m.Provider) == "openai" && role != "lead":
			e = AgentEntry{cliCodex, "openai", m.Model}
		default:
			e = AgentEntry{cliHermes, m.Provider, m.Model}
		}
		if validateAgentEntry(role, e) == nil && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

type roleChoice struct {
	Entries    []AgentEntry
	GoodAt     map[string][]string
	Customized bool
	Version    int
	ChangedAt  *time.Time
}

func cloneGoodAtMap(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		if len(v) > 0 {
			out[k] = slices.Clone(v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (st *agentStore) currentLocked(role string, legacy *modelStore) roleChoice {
	stored, ok := st.data.Roles[role]
	out := roleChoice{Version: stored.Version, ChangedAt: stored.ChangedAt}
	switch {
	case ok && len(stored.Entries) > 0:
		out.Entries, out.GoodAt, out.Customized = slices.Clone(stored.Entries), cloneGoodAtMap(stored.GoodAt), true
	case ok:
		out.Entries = slices.Clone(defaultAgentEntries[role])
	default:
		if migrated := migrateModels(role, legacy.pinnedForRun(role)); len(migrated) > 0 {
			out.Entries, out.Customized = migrated, true
		} else {
			out.Entries = slices.Clone(defaultAgentEntries[role])
		}
	}
	return out
}

func (st *agentStore) current(role string, legacy *modelStore) roleChoice {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.currentLocked(role, legacy)
}

// set replaces the choice of a role. No entries restores the default.
func (st *agentStore) set(role string, entries []AgentEntry, expectedVersion int, legacy *modelStore) error {
	return st.setMerged(role, entries, nil, expectedVersion, legacy)
}

// setMerged replaces the choice of a role. For each entry whose goodAtOverride slot is nil, the previously saved
// good_at for that same entry is preserved atomically under the store lock. No entries restores the default.
func (st *agentStore) setMerged(role string, entries []AgentEntry, goodAtOverrides []*[]string, expectedVersion int, legacy *modelStore) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	old := st.currentLocked(role, legacy)
	if expectedVersion != old.Version {
		return errVersionConflict
	}
	var goodAt map[string][]string
	if len(entries) > 0 {
		goodAt = map[string][]string{}
		for i, e := range entries {
			k := entryKey(e)
			if i < len(goodAtOverrides) && goodAtOverrides[i] != nil {
				if norm := normalizeGoodAt(*goodAtOverrides[i]); len(norm) > 0 {
					goodAt[k] = norm
				}
				continue
			}
			if prev := old.GoodAt[k]; len(prev) > 0 {
				goodAt[k] = slices.Clone(prev)
			}
		}
		if len(goodAt) == 0 {
			goodAt = nil
		}
	}
	prev, had := st.data.Roles[role]
	now := utcNow()
	st.data.Roles[role] = storedAgents{Entries: slices.Clone(entries), GoodAt: goodAt, Version: old.Version + 1, ChangedAt: &now}
	if err := st.saveLocked(); err != nil {
		if had {
			st.data.Roles[role] = prev
		} else {
			delete(st.data.Roles, role)
		}
		return err
	}
	st.warning = ""
	slog.Info("dispatcher role agents updated", "role", role, "old", formatAgentChain(old.Entries), "new", formatAgentChain(st.currentLocked(role, legacy).Entries))
	return nil
}

func (st *agentStore) saveLocked() error {
	f, err := os.CreateTemp(st.dir, ".agents-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = json.NewEncoder(f).Encode(st.data); err != nil {
		return err
	}
	if err = f.Chmod(0600); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(st.dir, agentsFileName)); err != nil {
		return err
	}
	d, err := os.Open(st.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func formatAgentChain(entries []AgentEntry) string {
	parts := make([]string, len(entries))
	for i, e := range entries {
		parts[i] = e.CLI + ":" + e.Provider + ":" + e.Model
	}
	return strings.Join(parts, ",")
}
