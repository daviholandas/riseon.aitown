// Package setup is the engine behind `aitown configure`: it inspects the workstation/Hub/Spoke bring-up state, renders
// the derived files (terraform.tfvars, .sops.yaml) from the single source of truth (config.yaml), and persists a
// resumable, secret-free progress file. It has NO terminal dependency: the interactive front-end lives in
// internal/setup/tui and only talks to the types and functions declared here (ADR-0012).
//
// Security invariants (enforced by tests):
//   - No secret is ever stored in State, logged, returned in a Snapshot or written to a generated file.
//   - The Hostinger/Cloudflare API tokens are EPHEMERAL: the setup flow keeps them in memory only and never calls
//     the credentials file. The age private key (~/.config/sops/age/keys.txt) is never read beyond its
//     "# public key:" comment line, and only that public recipient is returned.
//   - Generated files carry a "managed by aitown" header; an existing file without it is a Conflict and is never
//     overwritten unless Options.Force is set.
package setup

import (
	"context"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

// PhaseID identifies one stage of the bring-up, in execution order.
type PhaseID string

const (
	PhaseWorkstation PhaseID = "workstation" // tools, ssh key pair, age key pair
	PhaseProvider    PhaseID = "provider"    // VPS provider, discovered node ids/addresses
	PhaseDNS         PhaseID = "dns"         // domain, Cloudflare zone, generated terraform.tfvars
	PhaseHub         PhaseID = "hub"         // host-key trust, host init, generated .sops.yaml, secrets, provision
	PhaseTailnet     PhaseID = "tailnet"     // headscale enrolment, tailnet IPs recorded
	PhaseSpoke       PhaseID = "spoke"       // spoke provisioning and GitOps
	PhaseSecurity    PhaseID = "security"    // SSH lockdown, static audit
)

// Phases lists every phase in order.
var Phases = []PhaseID{PhaseWorkstation, PhaseProvider, PhaseDNS, PhaseHub, PhaseTailnet, PhaseSpoke, PhaseSecurity}

// Status is the outcome of one check.
type Status string

const (
	StatusDone      Status = "done"      // satisfied
	StatusPending   Status = "pending"   // not done yet, can be done now
	StatusBlocked   Status = "blocked"   // depends on an earlier phase
	StatusAttention Status = "attention" // done but drifted/invalid; needs the operator
)

// Check is one verifiable item inside a phase. Detail never contains a secret.
type Check struct {
	ID     string // stable machine id, e.g. "ssh.keypair", "tfvars.generated"
	Title  string // short human title
	Status Status
	Detail string // what was detected (paths, fingerprints, counts), never a secret
	Hint   string // the single next action (a command or a form field) when not done
}

// Phase groups checks.
type Phase struct {
	ID      PhaseID
	Title   string
	Summary string // one plain-language sentence: what this step achieves and why
	Checks  []Check
}

// Snapshot is the offline view of the bring-up, computed without touching the network.
type Snapshot struct {
	Phases []Phase
	Next   *Check // first non-done check in phase order, nil when everything is done
}

// Env carries the workstation context. RepoRoot is where terraform/ and .sops.yaml.example live.
type Env struct {
	ConfigPath string
	RepoRoot   string
	Config     config.Config
}

// Inspect computes the Snapshot. It reads config, local key files and generated files only (no network, no SSH).
func Inspect(ctx context.Context, env Env, st State) (Snapshot, error) {
	return inspect(ctx, env, st)
}

// FileAction says what Apply would do with a generated file.
type FileAction string

const (
	ActionCreate    FileAction = "create"
	ActionUpdate    FileAction = "update"
	ActionUnchanged FileAction = "unchanged"
	ActionConflict  FileAction = "conflict" // exists without the managed header (hand-edited): needs Force
)

// FileChange is one generated file. Content is plaintext non-secret config (public key, age RECIPIENT, domain, IPs).
type FileChange struct {
	Path    string // absolute
	Mode    uint32 // 0o644 for tfvars/.sops.yaml; they hold no secret
	Content []byte
	Action  FileAction
	Diff    string // unified diff against the existing file, empty for create/unchanged
}

// Options tune Render/Apply.
type Options struct {
	Force bool // overwrite a conflicting (unmanaged) file
}

// Render computes terraform/terraform.tfvars and .sops.yaml from config.yaml, ~/.ssh/<key>.pub and the age
// recipient. It never writes. Both files start with "# DO NOT EDIT: managed by aitown (aitown configure)".
func Render(env Env, opt Options) ([]FileChange, error) { return render(env, opt) }

// Apply writes the changes atomically (temp file + rename), refusing any ActionConflict unless opt.Force.
func Apply(changes []FileChange, opt Options) error { return apply(changes, opt) }

// Drift reports generated files whose on-disk content differs from what Render would produce (preflight uses it).
func Drift(env Env) ([]FileChange, error) { return drift(env) }

// AgeRecipient returns the public age recipient (age1...) from keysFile by reading ONLY its "# public key:" line.
func AgeRecipient(keysFile string) (string, error) { return ageRecipient(keysFile) }

// State is the resumable progress file (~/.config/aitown/setup-state.yaml, mode 0600). It holds no secret.
type State struct {
	WorkerEvidence   string            `yaml:"worker_evidence,omitempty"`
	WorkerVerifiedAt int64             `yaml:"worker_verified_at,omitempty"`
	TrustedHosts     map[string]string `yaml:"trusted_hosts,omitempty"`
	DeploymentStep   string            `yaml:"deployment_step,omitempty"`

	Version       int                `yaml:"version"`
	Completed     map[PhaseID]string `yaml:"completed,omitempty"` // phase -> RFC3339 completion time
	Current       PhaseID            `yaml:"current,omitempty"`
	BringUp       string             `yaml:"bring_up,omitempty"`
	GitOpsRepo    string             `yaml:"gitops_repo,omitempty"`
	BackupDrillAt map[string]int64   `yaml:"backup_drill_at,omitempty"`
	// FingerprintsTrusted records the SHA256:... host-key fingerprints the operator confirmed, per role
	// ("hub"/"spoke"); the tailnet host later reuses the same fingerprint instead of asking again.
	FingerprintsTrusted map[string]string `yaml:"fingerprints_trusted,omitempty"`
}

// StatePath returns setup-state.yaml next to the config file.
func StatePath(configPath string) string { return statePath(configPath) }

// LoadState reads the state file; a missing file yields the zero State.
func LoadState(path string) (State, error) { return loadState(path) }

// SaveState writes the state atomically with mode 0600.
func SaveState(path string, st State) error { return saveState(path, st) }
