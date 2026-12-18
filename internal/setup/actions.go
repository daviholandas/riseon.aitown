package setup

import (
	"context"
	"crypto/rand"

	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
)

type actionRunner struct {
	env       Env
	deps      RunnerDeps
	statePath string
}

func newActionRunner(env Env, deps RunnerDeps) Runner {
	if deps.HomeDir == "" {
		deps.HomeDir, _ = os.UserHomeDir()
	}
	return &actionRunner{env: env, deps: deps, statePath: StatePath(env.ConfigPath)}
}

// gate says what an action needs (check ids that must be done) and which check it completes.
type gate struct {
	needs []string
	done  string
}

const hubInstall = "sudo bash /opt/aitown/bootstrap/install-vps-tools.sh"

var digestInputs = []Input{
	{Key: "digest_hermes", Label: "Hermes image digest", Required: true, Validate: "digest", Help: "From the hub-images CI run summary (sha256:...)."},
	{Key: "digest_sandbox_broker", Label: "Sandbox broker digest", Required: true, Validate: "digest"},
	{Key: "digest_egress_proxy", Label: "Egress proxy digest", Required: true, Validate: "digest"},
	{Key: "digest_sandbox_base", Label: "Sandbox base digest", Required: true, Validate: "digest"},
	{Key: "digest_credential_gateway", Label: "Credential gateway digest", Required: true, Validate: "digest"},
	{Key: "digest_housekeeper", Label: "Housekeeper runner digest (optional)", Validate: "digest", Help: "Only for the opt-in Factory Housekeeper (COMPOSE_PROFILES=housekeeper). Leave empty to keep it disabled."},
	{Key: "digest_housekeeper_hub", Label: "Housekeeper API and poller digest (optional)", Validate: "digest", Help: "Only for the opt-in Factory Housekeeper; set together with the runner digest or not at all."},
}

var actionSpecs = []Action{
	{ID: "deployment", Phase: PhaseHub, Title: "Deploy both existing servers", Why: "Review DNS, bootstrap, Tailnet, Factory and GitOps together. SSH lockdown is separate.", TwoStep: true, Inputs: []Input{{Key: "gitops_repo", Label: "Private GitOps repository URL", Required: true, Validate: "repo-url"}}},

	{ID: "ws.ssh-key", Phase: PhaseWorkstation, Title: "Create the SSH key", Why: "The key this workstation uses to administer both VPS."},
	{ID: "ws.age-key", Phase: PhaseWorkstation, Title: "Create the age key", Why: "The key that encrypts your secret profiles; it never leaves this machine."},
	{ID: "ws.config", Phase: PhaseWorkstation, Title: "Save the base configuration", Why: "Writes config.yaml once; every other file is derived from it.", Inputs: []Input{
		{Key: "domain", Label: "Domain", Required: true, Validate: "domain", Help: "Your base domain, e.g. example.com."},
		{Key: "ssh_user", Label: "Initial SSH user", Default: "root", Help: "The provider's first login, usually root."},
		{Key: "ssh_key_path", Label: "SSH key path", Default: "~/.ssh/aitown_ed25519"}}},

	{ID: "provider.discover", Phase: PhaseProvider, Title: "Detect my VPS from Hostinger", Why: "Reads both servers' ids and addresses from your account. The token is used once and never stored.", Inputs: []Input{
		{Key: "hostinger_token", Label: "Hostinger API token", Secret: true, Required: true}}},
	{ID: "provider.manual", Phase: PhaseProvider, Title: "Enter the VPS addresses by hand", Why: "Use this when you do not want to give the provider token.", Inputs: []Input{
		{Key: "hub_host", Label: "Hub address", Required: true, Validate: "ipv4"},
		{Key: "spoke_host", Label: "Spoke address", Required: true, Validate: "ipv4"}}},

	{ID: "dns.settings", Phase: PhaseDNS, Title: "Set the domain and Cloudflare zone", Why: "Saved once in config.yaml.", Inputs: []Input{
		{Key: "domain", Label: "Domain", Required: true, Validate: "domain"},
		{Key: "zone_id", Label: "Cloudflare zone id", Required: true, Validate: "token-id"}}},
	{ID: "dns.render", Phase: PhaseDNS, Title: "Generate terraform.tfvars and .sops.yaml", Why: "Both files are produced from config.yaml; never edit them by hand."},

	{ID: "hub.trust-hostkey", Phase: PhaseHub, Title: "Trust the Hub's SSH host key", Why: "Type the fingerprint shown in your provider's console; it is compared with the server's real key.", Inputs: []Input{
		{Key: "host", Label: "Hub address", Required: true, Validate: "host"},
		{Key: "fingerprint", Label: "Fingerprint from the provider console", Required: true, Validate: "fingerprint", Help: "Compare out-of-band; do not copy it from this terminal."}}},
	{ID: "hub.host-init", Phase: PhaseHub, Title: "Create the admin account on the Hub", Why: "Adds the non-root 'ops' user and hardens SSH."},
	{ID: "hub.sync", Phase: PhaseHub, Title: "Copy the repository to the Hub", Why: "Ships `git archive HEAD` to /opt/aitown (nothing untracked)."},
	{ID: "hub.install-tools", Phase: PhaseHub, Title: "Install the Hub's tools", Why: "Docker, gVisor and the CLI tools the Hub needs."},
	{ID: "hub.secrets-init", Phase: PhaseHub, Title: "Create the Hub secrets", Why: "Builds the encrypted hub-core profile; passwords are generated for you.", Inputs: append([]Input{
		{Key: "cloudflare_dns_token", Label: "Cloudflare DNS token", Secret: true, Required: true, Help: "Zone DNS:Edit permission."},
		{Key: "komodo_admin_password", Label: "Komodo admin password", Secret: true, Help: "Leave empty to generate one."},
		{Key: "image_prefix", Label: "Image registry prefix", Required: true, Help: "e.g. ghcr.io/<owner>"},
		{Key: "repository", Label: "Repository", Required: true, Validate: "repo", Help: "<owner>/<repo> that built the images."}}, digestInputs...)},
	{ID: "secrets.wave1", Phase: PhaseHub, Title: "Configure Wave-1 secrets (guided wizard)", Why: "Collects external tokens & R2/S3 backup settings once, generates random passwords, and encrypts all wave-1 SOPS profiles locally."},
	{ID: "hub.secrets", Phase: PhaseHub, Title: "Send the secrets to the Hub", Why: "Streams the decrypted profiles over SSH; the age key stays here."},
	{ID: "hub.bring-up", Phase: PhaseHub, Title: "Bring up the Hub", Why: "Provisions the Hub and finishes tailnet enrolment in one pass.", TwoStep: true},

	{ID: "tailnet.join", Phase: PhaseTailnet, Title: "Join a machine to the tailnet", Why: "Enrols the node and records its tailnet address.", Inputs: []Input{
		{Key: "target", Label: "Machine (hub, spoke or workstation)", Required: true, Validate: "target", Default: "spoke"}}},
	{ID: "tailnet.switch", Phase: PhaseTailnet, Title: "Switch to the private tailnet addresses", Why: "From now on SSH uses the tailnet names."},

	{ID: "spoke.trust-hostkey", Phase: PhaseHub, Title: "Trust the Spoke's SSH host key", Why: "Type the fingerprint shown in your provider's console.", Inputs: []Input{
		{Key: "host", Label: "Spoke address", Required: true, Validate: "host"},
		{Key: "fingerprint", Label: "Fingerprint from the provider console", Required: true, Validate: "fingerprint"}}},
	{ID: "spoke.host-init", Phase: PhaseSpoke, Title: "Create the admin account on the Spoke", Why: "Adds the non-root 'ops' user and hardens SSH."},
	{ID: "spoke.sync", Phase: PhaseSpoke, Title: "Copy the repository to the Spoke", Why: "Ships `git archive HEAD` to /opt/aitown."},
	{ID: "spoke.install-tools", Phase: PhaseSpoke, Title: "Install the Spoke's tools", Why: "The tools K3s and GitOps need."},
	{ID: "spoke.provision", Phase: PhaseSpoke, Title: "Provision the Spoke", Why: "Installs K3s, Argo CD and the platform from your private GitOps repository.", TwoStep: true, Inputs: []Input{
		{Key: "gitops_repo", Label: "Private GitOps repository URL", Required: true, Validate: "repo-url"}}},
	{ID: "secrets.wave2", Phase: PhaseSpoke, Title: "Provision Forgejo bots & Wave-2 secrets", Why: "Creates Forgejo bots, the private riseon import organization and Woodpecker OAuth2, and encrypts the wave-2 profiles."},
	{ID: "spoke.secrets", Phase: PhaseSpoke, Title: "Send the secrets to the Spoke", Why: "Applies the encrypted Spoke profiles."},

	{ID: "sec.lockdown", Phase: PhaseSecurity, Title: "Lock SSH down to the tailnet", Why: "Closes public port 22 on both servers.", TwoStep: true},
	{ID: "sec.audit", Phase: PhaseSecurity, Title: "Run the security audit", Why: "Check repository and live services."},
}

var gates = map[string]gate{
	"deployment": {[]string{"hub.hostkey", "spoke.hostkey", "hub.profile", "secrets.wave1", "sops.generated"}, "spoke.up"},
	"ws.ssh-key": {nil, "ssh.keypair"}, "ws.age-key": {nil, "age.keypair"}, "ws.config": {nil, "config.valid"},
	"provider.discover": {[]string{"config.valid"}, "vps.addresses"}, "provider.manual": {[]string{"config.valid"}, "vps.addresses"},
	"dns.settings": {[]string{"config.valid"}, "dns.zone"}, "dns.render": {[]string{"dns.zone", "ssh.keypair", "age.keypair"}, "tfvars.generated"},
	"hub.trust-hostkey": {[]string{"vps.addresses", "ssh.keypair"}, "hub.hostkey"},
	"hub.host-init":     {[]string{"hub.hostkey"}, "hub.host-init"},
	"hub.sync":          {[]string{"hub.host-init"}, ""}, "hub.install-tools": {[]string{"hub.host-init"}, ""},
	"hub.secrets-init": {[]string{"hub.hostkey", "sops.generated"}, "hub.profile"},
	"secrets.wave1":    {[]string{"hub.hostkey", "spoke.hostkey", "sops.generated"}, "secrets.wave1"},
	"hub.secrets":      {[]string{"hub.profile", "hub.host-init"}, ""},
	"hub.bring-up":     {[]string{"hub.profile", "hub.host-init", "sops.generated"}, "hub.up"},
	"tailnet.join":     {[]string{"hub.host-init"}, "tailnet.spoke"}, "tailnet.switch": {[]string{"tailnet.hub", "tailnet.spoke"}, ""},
	"spoke.trust-hostkey": {[]string{"vps.addresses", "ssh.keypair"}, "spoke.hostkey"},
	"spoke.host-init":     {[]string{"spoke.hostkey"}, "spoke.host-init"},
	"spoke.sync":          {[]string{"spoke.host-init"}, ""}, "spoke.install-tools": {[]string{"spoke.host-init"}, ""},
	"spoke.provision": {[]string{"spoke.host-init", "hub.up"}, "spoke.up"}, "secrets.wave2": {[]string{"hub.up"}, "secrets.wave2"}, "spoke.secrets": {[]string{"spoke.host-init"}, ""},
	"sec.lockdown": {[]string{"spoke.up", "tailnet.hub", "tailnet.spoke"}, "sec.lockdown"}, "sec.audit": {nil, ""},
}

func (r *actionRunner) Actions(phase PhaseID, snap Snapshot) []Action {
	done := map[string]bool{}
	titles := map[string]string{}
	for _, p := range snap.Phases {
		for _, c := range p.Checks {
			titles[c.ID] = c.Title
			if c.Status == StatusDone {
				done[c.ID] = true
			}
		}
	}
	cfg := freshConfig(r.env)
	st := r.load()
	var out []Action
	recommended := false
	for _, spec := range actionSpecs {
		if spec.Phase != phase {
			continue
		}
		a := spec
		switch a.ID {
		case "secrets.wave1":
			a.Inputs = wave1Inputs(r.env.RepoRoot, cfg, st)
		case "secrets.wave2":
			a.Inputs = wave2Inputs()
		default:
			a.Inputs = append([]Input(nil), spec.Inputs...)
		}
		for i := range a.Inputs {
			switch a.Inputs[i].Key {
			case "domain":
				if a.Inputs[i].Default == "" && cfg.Domain != "example.com" {
					a.Inputs[i].Default = cfg.Domain
				}
			case "zone_id":
				a.Inputs[i].Default = cfg.DNS.ZoneID
			case "host":
				if strings.HasPrefix(a.ID, "spoke.") {
					a.Inputs[i].Default = cfg.Spoke.Host
				} else {
					a.Inputs[i].Default = cfg.Hub.Host
				}
			case "hub_host":
				a.Inputs[i].Default = cfg.Hub.Host
			case "spoke_host":
				a.Inputs[i].Default = cfg.Spoke.Host
			case "ssh_key_path":
				if cfg.SSH.KeyPath != "" {
					a.Inputs[i].Default = cfg.SSH.KeyPath
				}
			}
			if isPlaceholderHost(a.Inputs[i].Default) && strings.HasSuffix(a.Inputs[i].Key, "host") {
				a.Inputs[i].Default = ""
			}
		}
		g := gates[a.ID]
		for _, n := range g.needs {
			if !done[n] {
				a.Disabled = "First: " + titles[n]
				break
			}
		}
		if a.Disabled == "" && (a.ID == "ws.ssh-key" || a.ID == "ws.age-key" || a.ID == "secrets.wave1" || a.ID == "secrets.wave2") && done[g.done] {
			if a.ID == "secrets.wave1" || a.ID == "secrets.wave2" {
				a.Disabled = "Already encrypted"
			} else {
				a.Disabled = "Already created"
			}
		}
		if a.Disabled == "" && !recommended && g.done != "" && !done[g.done] {
			a.Recommended, recommended = true, true
		}
		out = append(out, a)
	}
	return out
}

func (r *actionRunner) spec(id string) (Action, bool) {
	for _, a := range actionSpecs {
		if a.ID == id {
			return a, true
		}
	}
	return Action{}, false
}

var (
	reFingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}=?$`)
	reDigest      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	reRepo        = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	reRepoURL     = regexp.MustCompile(`^(https://|ssh://|git@)[A-Za-z0-9._~:/@%+-]+$`)
	reHost        = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	reHash        = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reTokenID     = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	reTelegramBot = regexp.MustCompile(`^[0-9]+:[a-zA-Z0-9_-]+$`)
)

func validInput(kind, v string) bool {
	switch kind {
	case "domain":
		return config.DomainRE.MatchString(strings.ToLower(v))
	case "ipv4":
		ip := net.ParseIP(v)
		return ip != nil && ip.To4() != nil
	case "host":
		return reHost.MatchString(v)
	case "fingerprint":
		return reFingerprint.MatchString(v)
	case "digest":
		return reDigest.MatchString(v) && strings.Trim(strings.TrimPrefix(v, "sha256:"), "0") != ""
	case "repo":
		return reRepo.MatchString(v)
	case "repo-url":
		return reRepoURL.MatchString(v)
	case "https-repo-url":
		u, err := url.Parse(v)
		return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Path != ""
	case "target":
		return v == "hub" || v == "spoke" || v == "workstation"
	case "token-id":
		return reTokenID.MatchString(v)
	case "email":
		at := strings.IndexByte(v, '@')
		return at > 0 && at < len(v)-1 && !strings.ContainsAny(v, " \t\r\n") && strings.Contains(v[at+1:], ".")
	case "telegram-bot":
		return reTelegramBot.MatchString(v)
	case "nonzero-int":
		n, err := strconv.ParseInt(v, 10, 64)
		return err == nil && n != 0
	case "r2-account":
		return secrets.IsValidR2AccountID(v)
	case "r2-bucket":
		return secrets.IsValidR2Bucket(v)
	case "s3-url":
		return secrets.IsValidS3BaseURL(v)
	}
	return true
}

func (r *actionRunner) Run(ctx context.Context, req RunRequest, emit func(Event)) (Result, error) {
	if emit == nil {
		emit = func(Event) {}
	}
	spec, ok := r.spec(req.ActionID)
	if !ok {
		return Result{}, errors.New("unknown action")
	}
	snap, err := inspect(ctx, r.env, r.load())
	if err != nil {
		return Result{}, err
	}
	var liveAction Action
	foundAction := false
	for _, a := range r.Actions(spec.Phase, snap) {
		if a.ID == spec.ID {
			liveAction = a
			foundAction = true
			break
		}
	}
	if !foundAction {
		liveAction = spec
	}
	vals := req.Values
	if vals == nil {
		vals = map[string]string{}
	}
	for _, in := range liveAction.Inputs {
		if in.WhenKey != "" && strings.TrimSpace(vals[in.WhenKey]) != in.WhenValue {
			continue
		}
		v := strings.TrimSpace(vals[in.Key])
		vals[in.Key] = v
		if v == "" {
			if in.Required {
				return Result{}, fmt.Errorf("%s is required", in.Label)
			}
			continue
		}
		if !in.Secret && in.Validate != "nonzero-int" && strings.HasPrefix(v, "-") {
			return Result{}, fmt.Errorf("%s must not start with '-'", in.Label)
		}
		if in.Validate != "" && !validInput(in.Validate, v) {
			return Result{}, fmt.Errorf("%s is not valid", in.Label)
		}
	}
	if liveAction.Disabled != "" && !(spec.ID == "hub.bring-up" && r.load().BringUp != "") {
		return Result{}, errors.New(liveAction.Disabled)
	}
	if spec.ID == "sec.lockdown" {
		unlock, e := deploymentLock(r.statePath + ".lock")
		if e != nil {
			return Result{}, e
		}
		defer unlock()
	}
	if spec.ID == "deployment" {
		return r.Deploy(ctx, vals["gitops_repo"], req.Approve, emit)
	}
	if spec.TwoStep {
		hash, lines, perr := r.plan(ctx, spec.ID, vals)
		if perr != nil {
			return Result{}, redact(perr, vals)
		}
		if req.Approve == "" {
			return Result{Message: "Review the plan before it runs", Approval: &Approval{Hash: hash, Summary: lines}}, nil
		}
		if !strings.EqualFold(req.Approve, hash) {
			return Result{}, errors.New("the plan changed since you reviewed it; review the new plan")
		}
	}
	res, err := r.runAction(ctx, spec.ID, vals, req.Approve, emit)
	if err != nil {
		return Result{}, redact(err, vals)
	}
	if res.Message == "" {
		res.Message = "Done"
	}
	return res, nil
}

func redact(err error, vals map[string]string) error {
	s := err.Error()
	for _, v := range vals {
		if len(v) >= 4 {
			s = strings.ReplaceAll(s, v, "[redacted]")
		}
	}
	return errors.New(s)
}

// plan returns the approval hash and a human summary of what a TwoStep action will do.
func (r *actionRunner) plan(ctx context.Context, id string, vals map[string]string) (string, []string, error) {
	if id == "sec.lockdown" {
		out, err := r.aitown(ctx, nil, "security", "lockdown-ssh", "--target", "all", "--dry-run", "--json")
		if err != nil {
			return "", nil, err
		}
		var report struct {
			Hash    string
			Results []struct{ Target, Detail, Status, Fingerprint, TailnetIP string }
		}
		if json.Unmarshal([]byte(out), &report) != nil || !reHash.MatchString(report.Hash) || len(report.Results) != 2 {
			return "", nil, errors.New("invalid SSH lockdown preview")
		}
		var lines []string
		for i, row := range report.Results {
			if row.Target != []string{"hub", "spoke"}[i] || row.Status != "planned" || row.Detail == "" {
				return "", nil, errors.New("incomplete SSH lockdown preview")
			}
			lines = append(lines, row.Target+" "+row.Fingerprint+": "+row.Detail)
		}
		return report.Hash, lines, nil
	}
	args := []string{"provision", "--target", targetOf(id), "--dry-run", "--json"}
	if id == "spoke.provision" {
		args = append(args, "--gitops-repo="+vals["gitops_repo"])
	}
	out, err := r.aitown(ctx, nil, args...)
	if err != nil {
		return "", nil, err
	}
	var doc struct {
		Plan struct {
			Hash  string `json:"hash"`
			Steps []struct {
				Description string `json:"description"`
			} `json:"steps"`
		} `json:"plan"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &doc); err != nil || !reHash.MatchString(doc.Plan.Hash) {
		return "", nil, errors.New("could not read the plan from the provisioning dry-run")
	}
	lines := make([]string, 0, len(doc.Plan.Steps))
	for _, s := range doc.Plan.Steps {
		lines = append(lines, s.Description)
	}
	return doc.Plan.Hash, lines, nil
}

func targetOf(id string) string {
	if strings.HasPrefix(id, "spoke.") {
		return "spoke"
	}
	return "hub"
}

// aitown runs a sub-command of this binary; tool runs an external program. Neither ever receives a secret on argv.
func (r *actionRunner) aitown(ctx context.Context, env []string, args ...string) (string, error) {
	if r.deps.Exec == nil || r.deps.Self == "" {
		return "", errors.New("the setup executor is unavailable")
	}
	if r.env.RepoRoot != "" {
		args = append([]string{"--repo", r.env.RepoRoot}, args...)
	}
	if r.env.ConfigPath != "" {
		args = append([]string{"--config", r.env.ConfigPath}, args...)
	}
	return r.deps.Exec(ctx, env, r.deps.Self, args...)
}

func (r *actionRunner) tool(ctx context.Context, name string, args ...string) (string, error) {
	if r.deps.Exec == nil {
		return "", errors.New("the setup executor is unavailable")
	}
	return r.deps.Exec(ctx, nil, name, args...)
}

func (r *actionRunner) load() State {
	st, _ := LoadState(r.statePath)
	return st
}

func (r *actionRunner) mutate(fn func(*State)) error {
	st, err := LoadState(r.statePath)
	if err != nil {
		return err
	}
	fn(&st)
	return SaveState(r.statePath, st)
}

func (r *actionRunner) complete(p PhaseID) error {
	return r.mutate(func(s *State) {
		if s.Completed == nil {
			s.Completed = map[PhaseID]string{}
		}
		s.Completed[p] = time.Now().UTC().Format(time.RFC3339)
	})
}

func (r *actionRunner) saveConfig(fn func(*config.Config) error) error {
	cfg, err := config.Load(r.env.ConfigPath)
	if err != nil {
		cfg = config.ExampleConfig()
	}
	if err := fn(&cfg); err != nil {
		return err
	}
	return config.Save(r.env.ConfigPath, cfg)
}

func (r *actionRunner) runAction(ctx context.Context, id string, v map[string]string, approve string, emit func(Event)) (Result, error) {
	step := func(label string, f func() (string, error)) (string, error) {
		emit(Event{Step: label, Line: label + "…"})
		out, err := f()
		if err == nil {
			emit(Event{Step: label, Line: label + ": done", Done: true})
		}
		return out, err
	}
	cmd := func(label string, args ...string) (string, error) {
		return step(label, func() (string, error) { return r.aitown(ctx, nil, args...) })
	}
	cfg := freshConfig(r.env)
	key := config.ExpandTilde(cfg.SSH.KeyPath)

	switch id {
	case "ws.ssh-key":
		if _, err := os.Stat(key); err == nil {
			return Result{}, errors.New("an SSH key already exists there; refusing to overwrite it")
		}
		if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
			return Result{}, err
		}
		_, err := step("Create the SSH key", func() (string, error) {
			return r.tool(ctx, "ssh-keygen", "-t", "ed25519", "-N", "", "-C", "aitown-admin", "-f", key)
		})
		return Result{Message: "SSH key created", Changed: []string{key, key + ".pub"}}, err
	case "ws.age-key":
		p := filepath.Join(r.deps.HomeDir, ".config", "sops", "age", "keys.txt")
		if _, err := os.Stat(p); err == nil {
			return Result{}, errors.New("an age key already exists; refusing to overwrite it")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return Result{}, err
		}
		_, err := step("Create the age key", func() (string, error) { return r.tool(ctx, "age-keygen", "-o", p) })
		if err == nil {
			err = os.Chmod(p, 0o600)
		}
		return Result{Message: "Age key created", Changed: []string{p}, NextHint: "Back it up offline: losing it makes every secret unreadable."}, err
	case "ws.config":
		err := r.saveConfig(func(c *config.Config) error {
			if err := c.ApplyDomain(v["domain"]); err != nil {
				return err
			}
			c.SSH.KeyPath = defaultStr(v["ssh_key_path"], "~/.ssh/aitown_ed25519")
			c.Hub.SSHUser = defaultStr(v["ssh_user"], "root")
			c.Spoke.SSHUser = c.Hub.SSHUser
			return nil
		})
		return Result{Message: "Configuration saved", Changed: []string{"config.yaml"}}, err
	case "provider.discover":
		name := cfg.Provider.TokenEnv
		if name == "" {
			name = "HOSTINGER_API_TOKEN"
		}
		_, err := step("Read the VPS from the provider", func() (string, error) {
			return r.aitown(ctx, []string{name + "=" + v["hostinger_token"]}, "configure", "provider", "sync")
		})
		return Result{Message: "VPS ids and addresses saved", Changed: []string{"provider.hub_vps_id", "provider.spoke_vps_id", "hub.host", "spoke.host"}}, err
	case "provider.manual":
		err := r.saveConfig(func(c *config.Config) error {
			c.Hub.Host, c.Spoke.Host = v["hub_host"], v["spoke_host"]
			return nil
		})
		return Result{Message: "VPS addresses saved", Changed: []string{"hub.host", "spoke.host"}}, err
	case "dns.settings":
		err := r.saveConfig(func(c *config.Config) error {
			if err := c.ApplyDomain(v["domain"]); err != nil {
				return err
			}
			c.DNS.ZoneID = v["zone_id"]
			return nil
		})
		return Result{Message: "Domain and zone saved", Changed: []string{"domain", "dns.zone_id"}}, err
	case "dns.render":
		env := r.env
		env.Config = cfg
		changes, err := Render(env, Options{})
		if err == nil {
			err = Apply(changes, Options{})
		}
		return Result{Message: "terraform.tfvars and .sops.yaml generated", Changed: []string{"terraform/terraform.tfvars", ".sops.yaml"}}, err
	case "hub.trust-hostkey", "spoke.trust-hostkey":
		role := targetOf(id)
		host := cfg.Hub.Host
		if role == "spoke" {
			host = cfg.Spoke.Host
		}
		if v["host"] != host {
			return Result{}, errors.New("the fingerprint must match the configured server")
		}
		_, err := cmd("Verify the "+role+" host key", "configure", "host-key", "trust", "--host="+v["host"], "--fingerprint="+v["fingerprint"])
		if err == nil {
			err = RecordTrust(r.env.ConfigPath, role, host, v["fingerprint"])
		}
		return Result{Message: "Host key trusted", Changed: []string{"known_hosts"}}, err
	case "hub.host-init", "spoke.host-init":
		_, err := cmd("Create the admin account", "provision", "init", "--target", targetOf(id), "--pubkey="+key+".pub")
		return Result{Message: "Admin account created; SSH now uses ops", Changed: []string{targetOf(id) + ".ssh_user"}}, err
	case "hub.sync", "spoke.sync":
		_, err := cmd("Copy the repository", "provision", "sync", "--target", targetOf(id))
		return Result{Message: "Repository copied"}, err
	case "hub.install-tools", "spoke.install-tools":
		_, err := cmd("Install tools", "ssh", "--target", targetOf(id), hubInstall)
		return Result{Message: "Tools installed"}, err
	case "hub.secrets-init":
		msg, err := r.initHubCore(ctx, cfg, v, emit)
		return Result{Message: msg, Changed: []string{"secrets/hub-core.sops.yaml"}}, err
	case "secrets.wave1":
		return r.runWave1Secrets(ctx, cfg, v, emit)
	case "secrets.wave2":
		return r.runWave2Secrets(ctx, cfg, v, emit)
	case "hub.secrets", "spoke.secrets":
		_, err := cmd("Send the secrets", "configure", "secrets", "apply", "--target", targetOf(id))
		return Result{Message: "Secrets applied"}, err
	case "tailnet.join":
		_, err := cmd("Join "+v["target"]+" to the tailnet", "configure", "tailnet", "join", "--target", v["target"], "--json")
		if err != nil {
			return Result{}, err
		}
		hint := ""
		if v["target"] == "hub" || v["target"] == "spoke" {
			if uerr := r.recordTailnetIPs(ctx); uerr == nil {
				hint = "Run “Send the secrets to the Hub” so the Hub learns the new address."
			}
		}
		return Result{Message: "Joined the tailnet", NextHint: hint}, nil
	case "tailnet.switch":
		_, err := cmd("Switch to tailnet addresses", "configure", "tailnet", "switch")
		return Result{Message: "SSH now uses the tailnet names"}, err
	case "spoke.provision":
		_, err := cmd("Provision the Spoke", "provision", "--target", "spoke", "--approve-plan="+approve, "--gitops-repo="+v["gitops_repo"])
		if err == nil {
			err = r.complete(PhaseSpoke)
		}
		return Result{Message: "Spoke provisioned", NextHint: "Now send the Spoke secrets."}, err
	case "sec.lockdown":
		_, err := cmd("Verify before lockdown", "configure", "verify", "--json")
		if err == nil {
			_, err = cmd("Lock SSH down", "security", "lockdown-ssh", "--target", "all", "--approve-plan="+approve, "--json")
		}
		if err == nil {
			_, err = cmd("Verify private access", "release", "check", "--json")
		}
		if err == nil {
			err = r.complete(PhaseSecurity)
		}
		return Result{Message: "Public SSH is closed"}, err
	case "sec.audit":
		_, err := cmd("Run the audit", "security", "audit", "--full", "--json")
		return Result{Message: "Security audit passed"}, err
	case "hub.bring-up":
		return r.bringUp(ctx, approve, emit)
	}
	return Result{}, errors.New("action is not implemented")
}

func defaultStr(v, d string) string {
	if strings.TrimSpace(v) == "" {
		return d
	}
	return v
}

// bringUp provisions the Hub and completes the tailnet hand-off that used to need two manual runs. Progress is
// persisted after every sub-step, so a failure resumes where it stopped.
func (r *actionRunner) bringUp(ctx context.Context, approve string, emit func(Event)) (Result, error) {
	order := []string{"provision", "join-hub", "join-spoke", "record-ips", "apply-secrets", "provision-again"}
	cur := r.load().BringUp
	if cur == "" {
		cur = order[0]
	}
	idx := 0
	for i, s := range order {
		if s == cur {
			idx = i
		}
	}
	note := func(label string) { emit(Event{Step: label, Line: label + "…"}) }
	for ; idx < len(order); idx++ {
		name := order[idx]
		if err := r.mutate(func(s *State) { s.BringUp = name }); err != nil {
			return Result{}, err
		}
		switch name {
		case "provision", "provision-again":
			note("Provision the Hub")
			out, err := r.aitown(ctx, nil, "provision", "--target", "hub", "--approve-plan="+approve, "--json")
			if err != nil {
				return Result{}, err
			}
			var rep struct{ Status string }
			if json.Unmarshal([]byte(out), &rep) != nil || (rep.Status != "applied" && (rep.Status != "awaiting-tailnet" || name != "provision")) {
				return Result{}, errors.New("Hub did not reach the required state")
			}
			if name == "provision" && rep.Status == "applied" {
				idx = len(order) // already complete: nothing left to hand off
			}
		case "join-hub":
			note("Join the Hub to the tailnet")
			if _, err := r.aitown(ctx, nil, "configure", "tailnet", "join", "--target", "hub", "--json"); err != nil {
				return Result{}, err
			}
		case "join-spoke":
			c := freshConfig(r.env)
			if c.Spoke.SSHUser == "" || c.Spoke.SSHUser == "root" || c.Spoke.TailscaleIP != "" {
				emit(Event{Step: "Join the Spoke", Line: "Spoke not ready yet; its address is recorded when you join it later"})
				continue
			}
			note("Join the Spoke to the tailnet")
			if _, err := r.aitown(ctx, nil, "configure", "tailnet", "join", "--target", "spoke", "--json"); err != nil {
				return Result{}, err
			}
		case "record-ips":
			note("Record the tailnet addresses in the Hub secrets")
			if err := r.recordTailnetIPs(ctx); err != nil {
				return Result{}, err
			}
		case "apply-secrets":
			note("Send the secrets to the Hub")
			if _, err := r.aitown(ctx, nil, "configure", "secrets", "apply", "--target", "hub"); err != nil {
				return Result{}, err
			}
		}
	}
	if err := r.mutate(func(s *State) { s.BringUp = "" }); err != nil {
		return Result{}, err
	}
	if err := r.complete(PhaseHub); err != nil {
		return Result{}, err
	}
	hint := ""
	if freshConfig(r.env).Spoke.TailscaleIP == "" {
		hint = "Join the Spoke to the tailnet, then send the Hub secrets again so it learns the Spoke's address."
	}
	return Result{Message: "The Hub is up", NextHint: hint}, nil
}

// recordTailnetIPs writes the tailnet addresses that config.yaml already knows into the hub-core profile.
func (r *actionRunner) recordTailnetIPs(ctx context.Context) error {
	cfg := freshConfig(r.env)
	kv := map[string]string{}
	if cfg.Hub.TailscaleIP != "" {
		kv["HUB_TAILNET_IP"] = cfg.Hub.TailscaleIP
	}
	if cfg.Spoke.TailscaleIP != "" {
		kv["SPOKE_TAILNET_IP"] = cfg.Spoke.TailscaleIP
	}
	if len(kv) == 0 {
		return errors.New("no tailnet address is recorded yet")
	}
	return updateHubCore(ctx, r.deps, r.env.RepoRoot, kv)
}

func randomSecret(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
