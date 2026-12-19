package setup

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/provision"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/security"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// The private Terraform plan never enters the event stream, git archive or JSON report.
func (r *actionRunner) dnsPath() string {
	return filepath.Join(filepath.Dir(r.statePath), "dns.tfplan")
}

func (r *actionRunner) deployLogPath() string {
	if strings.TrimSpace(r.statePath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(r.statePath), "deploy-last.log")
}

var (
	reDiagAgeKey = regexp.MustCompile(`AGE-SECRET-KEY-[A-Z0-9]+`)
	reDiagBearer = regexp.MustCompile(`(?i)(bearer\s+)\S+`)
	reDiagKV     = regexp.MustCompile(`(?i)((?:password|passwd|secret|token|api[_-]?key)\s*[:=]\s*["']?)[^\s"',}]+`)
	reDiagBotTok = regexp.MustCompile(`\b\d{6,12}:[A-Za-z0-9_-]{20,}\b`)
)

func sanitizeDiagnostic(s string) string {
	s = reDiagAgeKey.ReplaceAllString(s, "[redacted]")
	s = reDiagBearer.ReplaceAllString(s, "${1}[redacted]")
	s = reDiagKV.ReplaceAllString(s, "${1}[redacted]")
	s = reDiagBotTok.ReplaceAllString(s, "[redacted]")
	return s
}

func collapseAndTruncate(s string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(s), " ")
	if collapsed == "" {
		return ""
	}
	if utf8.RuneCountInString(collapsed) <= maxRunes {
		return collapsed
	}
	runes := []rune(collapsed)
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}

func extractErrorSummary(out string, err error) string {
	sanOut := sanitizeDiagnostic(out)
	sanErr := ""
	if err != nil {
		sanErr = sanitizeDiagnostic(err.Error())
	}
	markers := []string{"fatal:", "FAILED!", "ERROR:", "Permission denied", "Error:"}
	findMarked := func(text string) string {
		lines := strings.Split(text, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			trimmed := strings.TrimSpace(lines[i])
			if trimmed == "" {
				continue
			}
			for _, m := range markers {
				if strings.Contains(trimmed, m) {
					return trimmed
				}
			}
		}
		return ""
	}
	if line := findMarked(sanOut); line != "" {
		return collapseAndTruncate(line, 240)
	}
	if line := findMarked(sanErr); line != "" {
		return collapseAndTruncate(line, 240)
	}
	lastLine := func(text string) string {
		lines := strings.Split(text, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if trimmed := strings.TrimSpace(lines[i]); trimmed != "" {
				return trimmed
			}
		}
		return ""
	}
	if line := lastLine(sanErr); line != "" {
		return collapseAndTruncate(line, 240)
	}
	if line := lastLine(sanOut); line != "" {
		return collapseAndTruncate(line, 240)
	}
	return ""
}

func tailUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	s = s[len(s)-maxBytes:]
	for len(s) > 0 && (s[0]&0xc0) == 0x80 {
		s = s[1:]
	}
	return s
}

func writeFilePrivate(path string, content []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".aitown-log-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(content)
	}
	if err == nil {
		err = f.Sync()
	}
	if cErr := f.Close(); err == nil {
		err = cErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (r *actionRunner) recordDeployFailure(step string, skipLog bool, out string, err error) (string, string) {
	if skipLog {
		return "", extractErrorSummary("", err)
	}
	summary := extractErrorSummary(out, err)
	logPath := r.deployLogPath()
	if logPath == "" {
		return "", summary
	}
	var b strings.Builder
	fmt.Fprintf(&b, "step: %s\ntimestamp: %s\n", step, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		fmt.Fprintf(&b, "error: %s\n", sanitizeDiagnostic(err.Error()))
	}
	if trimmed := strings.TrimSpace(out); trimmed != "" {
		sanOut := tailUTF8(sanitizeDiagnostic(trimmed), 64<<10)
		fmt.Fprintf(&b, "\n--- output ---\n%s\n", sanOut)
	}
	if wErr := writeFilePrivate(logPath, []byte(b.String())); wErr != nil {
		return "", summary
	}
	return logPath, summary
}

func formatDeployStepError(prefix, summary, logPath, fallbackSuffix string) error {
	if summary != "" && logPath != "" {
		return fmt.Errorf("%s: %s (log: %s)", prefix, summary, logPath)
	}
	if summary != "" {
		return fmt.Errorf("%s: %s", prefix, summary)
	}
	if fallbackSuffix != "" {
		return fmt.Errorf("%s; %s", prefix, fallbackSuffix)
	}
	return errors.New(prefix)
}

func checkDNS(raw string, c config.Config) (string, error) {
	var plan struct {
		Errored bool
		Changes []struct {
			Address string
			Change  struct {
				Actions []string
				After   struct {
					Name, Content, Type string
					Zone                string `json:"zone_id"`
					Proxied             *bool
				}
			}
		} `json:"resource_changes"`
	}
	if json.Unmarshal([]byte(raw), &plan) != nil || plan.Errored {
		return "", errors.New("invalid Terraform plan")
	}
	action := ""
	for _, resource := range plan.Changes {
		a := strings.Join(resource.Change.Actions, ",")
		if resource.Address != `module.cloudflare_dns[0].cloudflare_dns_record.a["headscale"]` {
			if a == "no-op" {
				continue
			}
			return "", errors.New("refused changes outside the Headscale DNS record")
		}
		after := resource.Change.After
		if action != "" || (a != "no-op" && a != "create" && a != "update") || after.Zone != c.DNS.ZoneID || after.Name != "headscale."+c.Domain || after.Type != "A" || after.Content != c.Hub.Host || after.Proxied == nil || *after.Proxied {
			return "", errors.New("refused unexpected DNS change or replacement")
		}
		action = a
	}
	if action == "" {
		return "", errors.New("Headscale record missing from Terraform plan")
	}
	return action, nil
}

func (r *actionRunner) terraform(ctx context.Context, args ...string) (string, error) {
	token := os.Getenv("CLOUDFLARE_API_TOKEN")
	if token == "" {
		return "", errors.New("set CLOUDFLARE_API_TOKEN for DNS-only Terraform operations")
	}
	args = append([]string{"-chdir=" + filepath.Join(r.env.RepoRoot, "terraform")}, args...)
	out, err := r.deps.Exec(ctx, []string{"CLOUDFLARE_API_TOKEN=" + token}, "terraform", args...)
	if err != nil {
		return "", fmt.Errorf("Terraform %s failed (private diagnostics suppressed)", args[1])
	}
	return out, nil
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func fileDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("missing or unsafe input %s", filepath.Base(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return digest(data), nil
}

var gitRevision = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func validCredentialFreeRepoURL(repo string) bool {
	if !validInput("repo-url", repo) {
		return false
	}
	if strings.HasPrefix(repo, "git@") {
		rest := strings.TrimPrefix(repo, "git@")
		host, path, ok := strings.Cut(rest, ":")
		return ok && host != "" && path != "" && !strings.Contains(rest, "@") && !strings.Contains(host, "/")
	}
	u, err := url.Parse(repo)
	return err == nil && (u.Scheme == "https" || u.Scheme == "ssh") && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func (r *actionRunner) deploymentPlan(ctx context.Context, repo string, prepare bool) (*Approval, string, string, error) {
	cfg, err := config.Load(r.env.ConfigPath)
	if err != nil {
		return nil, "", "", err
	}
	if err = cfg.Validate(); err != nil {
		return nil, "", "", err
	}
	if !validCredentialFreeRepoURL(repo) {
		return nil, "", "", errors.New("a credential-free private GitOps URL is required")
	}
	st, err := LoadState(r.statePath)
	if err != nil {
		return nil, "", "", err
	}
	if cfg.Hub.Host == cfg.Spoke.Host || st.FingerprintsTrusted["hub"] == st.FingerprintsTrusted["spoke"] {
		return nil, "", "", errors.New("two distinct VPS and verified fingerprints are required")
	}
	for role, h := range map[string]config.HostConfig{"hub": cfg.Hub, "spoke": cfg.Spoke} {
		if !reFingerprint.MatchString(st.FingerprintsTrusted[role]) || st.TrustedHosts[role] != h.Host {
			return nil, "", "", fmt.Errorf("verify the %s host key for the current address", role)
		}
	}
	rev, err := r.tool(ctx, "git", "-C", r.env.RepoRoot, "rev-parse", "--verify", "HEAD")
	rev = strings.TrimSpace(rev)
	if err != nil || !gitRevision.MatchString(rev) {
		return nil, "", "", errors.New("cannot resolve deployment commit")
	}
	dirty, err := r.tool(ctx, "git", "-C", r.env.RepoRoot, "status", "--porcelain", "--untracked-files=normal")
	if err != nil || strings.TrimSpace(dirty) != "" {
		return nil, "", "", errors.New("deploy from a clean, reviewed checkout; sync ships only committed files")
	}
	inputs := map[string]string{}
	paths := []string{config.ExpandTilde(cfg.SSH.KeyPath) + ".pub", config.ExpandTilde(cfg.SSH.KnownHostsPath), filepath.Join(r.env.RepoRoot, ".sops.yaml"), r.deps.Self}
	var missing, deferred []string
	for _, p := range secrets.Catalog(r.env.RepoRoot) {
		if _, e := os.Lstat(p.FilePath); os.IsNotExist(e) {
			if deferredProfile(p.Name) {
				deferred = append(deferred, p.Name)
			} else if p.Name != "spoke-cloudflared" && !p.Optional {
				missing = append(missing, p.Name)
			}
			continue
		}
		paths = append(paths, p.FilePath)
	}
	if len(missing) > 0 {
		return nil, "", "", fmt.Errorf("missing encrypted profiles: %s", strings.Join(missing, ", "))
	}
	for _, path := range paths {
		inputs[path], err = fileDigest(path)
		if err != nil {
			return nil, "", "", err
		}
	}
	if _, err = provision.CheckTailnetMembership(ctx, provision.TailnetJoinOptions{
		Target: "workstation",
		Domain: cfg.Domain,
		RunLocal: func(ctx context.Context, _ io.Reader, name string, args ...string) (string, error) {
			return r.tool(ctx, name, args...)
		},
	}); err != nil {
		return nil, "", "", err
	}
	if _, err = r.aitown(ctx, nil, "security", "audit", "--static", "--json"); err != nil {
		return nil, "", "", errors.New("static security audit failed")
	}
	if _, err = r.aitown(ctx, nil, "configure", "secrets", "apply", "--target", "all", "--dry-run", "--json"); err != nil {
		return nil, "", "", errors.New("encrypted profile preflight failed")
	}
	dns := "Verify externally managed Headscale DNS"
	if cfg.DNS.Provider == "cloudflare" {
		changes, e := Drift(r.env)
		if e != nil || len(changes) > 0 {
			return nil, "", "", errors.New("review and regenerate managed DNS and SOPS inputs first")
		}
		tf := filepath.Join(r.env.RepoRoot, "terraform", "terraform.tfvars")
		inputs[tf], err = fileDigest(tf)
		if err != nil {
			return nil, "", "", err
		}
		if prepare {
			if _, err = r.terraform(ctx, "init", "-input=false", "-lockfile=readonly"); err != nil {
				return nil, "", "", err
			}
			f, e := os.CreateTemp(filepath.Dir(r.statePath), "dns-*.tfplan")
			if e != nil {
				return nil, "", "", e
			}
			f.Close()
			defer os.Remove(f.Name())
			if _, err = r.terraform(ctx, "plan", "-input=false", "-var=enable_hostinger=false", "-out="+f.Name()); err != nil {
				return nil, "", "", err
			}
			if err = os.Chmod(f.Name(), 0600); err != nil {
				return nil, "", "", err
			}
			if err = os.Rename(f.Name(), r.dnsPath()); err != nil {
				return nil, "", "", err
			}
		}
		inputs["dns"], err = fileDigest(r.dnsPath())
		if err != nil {
			return nil, "", "", err
		}
		raw, e := r.terraform(ctx, "show", "-json", r.dnsPath())
		if e != nil {
			return nil, "", "", e
		}
		action, e := checkDNS(raw, cfg)
		if e != nil {
			return nil, "", "", e
		}
		dns = "DNS " + action + ": headscale." + cfg.Domain + " -> " + cfg.Hub.Host
	} else if cfg.DNS.Provider != "manual" {
		return nil, "", "", errors.New("choose Cloudflare or manual DNS for existing nodes")
	}
	summary := []string{"Commit " + rev, "Hub " + cfg.Hub.Host + " " + st.FingerprintsTrusted["hub"], "Spoke " + cfg.Spoke.Host + " " + st.FingerprintsTrusted["spoke"], dns, "Create/verify ops, sync revision, install host tools and baseline on both existing VPS", "Apply encrypted profiles, start Headscale, enroll both nodes and this workstation, pin private SSH identities", "Converge Hub, Factory, K3s and Argo CD using " + repo, "Run full audit and smoke checks. Public SSH stays open until separately approved."}
	if len(deferred) > 0 {
		summary = append(summary, "Pause after infrastructure setup for Forgejo credentials: "+strings.Join(deferred, ", "))
	} else {
		summary = append(summary, "Create, verify and remove a disposable gVisor worker")
	}
	b, err := json.Marshal([]any{cfg, summary, inputs, st.FingerprintsTrusted})
	if err != nil {
		return nil, "", "", err
	}
	return &Approval{Hash: digest(b), Summary: summary}, rev, inputs["dns"], nil
}

// Deploy converges existing servers only. A retry re-plans any changed inputs and
// revalidates live services instead of accepting local phase flags as evidence.
func (r *actionRunner) Deploy(ctx context.Context, repo, approve string, emit func(Event)) (Result, error) {
	if emit == nil {
		emit = func(Event) {}
	}
	unlock, err := deploymentLock(r.statePath + ".lock")
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	plan, rev, dnsDigest, err := r.deploymentPlan(ctx, repo, approve == "")
	if err != nil {
		return Result{}, err
	}
	if approve == "" {
		return Result{Approval: plan, Message: "Review changes to both existing servers"}, nil
	}
	if plan.Hash != approve {
		return Result{}, errors.New("deployment inputs changed; review a new plan")
	}
	err = r.deploy(ctx, repo, rev, dnsDigest, emit)
	if err != nil {
		return Result{}, err
	}
	return Result{Message: "Deployment verified. Review the separate SSH lockdown plan."}, nil
}

func (r *actionRunner) deploy(ctx context.Context, repo, rev, dnsDigest string, emit func(Event)) error {
	cfg := freshConfig(r.env)
	if err := r.mutate(func(s *State) { s.Completed = nil; s.WorkerEvidence = ""; s.WorkerVerifiedAt = 0 }); err != nil {
		return err
	}
	run := func(step string, args ...string) error {
		emit(Event{Step: step, Line: step})
		if err := r.mutate(func(st *State) { st.DeploymentStep = step }); err != nil {
			return err
		}
		sub, cancel := context.WithTimeout(ctx, 30*time.Minute)
		defer cancel()
		out, err := r.aitown(sub, nil, args...)
		if err != nil {
			skipLog := len(args) >= 2 && args[1] == "secrets"
			logPath, summary := r.recordDeployFailure(step, skipLog, out, err)
			if summary != "" {
				emit(Event{Step: step, Line: summary})
			}
			return formatDeployStepError(step+" failed", summary, logPath, "review the current state before resuming")
		}
		return nil
	}
	roles := []string{"hub", "spoke"}
	for _, role := range roles {
		if err := run("Check Ubuntu and sudo on "+role, "ssh", "--target", role, `test "$(id -u)" = 0 || sudo -n true || exit 1; . /etc/os-release && test "$ID" = ubuntu && test "$VERSION_ID" = 26.04`); err != nil {
			return err
		}
	}
	if cfg.DNS.Provider == "cloudflare" {
		defer os.Remove(r.dnsPath())
		got, err := fileDigest(r.dnsPath())
		if err != nil || got != dnsDigest {
			return errors.New("Terraform DNS plan changed after approval; review a new plan")
		}
		if _, err := r.terraform(ctx, "apply", "-input=false", r.dnsPath()); err != nil {
			return err
		}
	}
	for _, role := range roles {
		if err := run("Verify admin on "+role, "provision", "init", "--target", role, "--pubkey="+config.ExpandTilde(cfg.SSH.KeyPath)+".pub"); err != nil {
			return err
		}
	}
	if err := run("Sync approved commit", "provision", "sync", "--target", "all", "--ref", rev); err != nil {
		return err
	}
	for _, role := range roles {
		if err := run("Install tools on "+role, "ssh", "--target", role, hubInstall); err != nil {
			return err
		}
		if err := run("Prepare "+role, "ssh", "--target", role, "cd /opt/aitown && sudo ansible-playbook -i localhost, -c local --tags base,nftables,tailscale ansible/"+role+".yml"); err != nil {
			return err
		}
	}
	if err := run("Apply Hub profiles", "configure", "secrets", "apply", "--target", "hub"); err != nil {
		return err
	}
	provision := func(role string) (string, error) {
		values := map[string]string{"gitops_repo": repo}
		hash, _, e := r.plan(ctx, role+".provision", values)
		if e != nil {
			return "", e
		}
		args := []string{"provision", "--target", role, "--approve-plan=" + hash, "--json"}
		if role == "spoke" {
			args = append(args, "--gitops-repo="+repo)
		}
		emit(Event{Step: role, Line: "Converge " + role})
		raw, e := r.aitown(ctx, nil, args...)
		var report struct{ Status string }
		if e != nil || json.Unmarshal([]byte(raw), &report) != nil || (report.Status != "applied" && report.Status != "awaiting-tailnet") {
			provErr := e
			if provErr == nil {
				provErr = fmt.Errorf("unexpected %s status %q", role, report.Status)
			}
			logPath, summary := r.recordDeployFailure("Converge "+role, false, raw, provErr)
			return "", formatDeployStepError(role+" did not converge", summary, logPath, "")
		}
		return report.Status, nil
	}
	if _, err := provision("hub"); err != nil {
		return err
	}
	for _, role := range []string{"hub", "spoke", "workstation"} {
		if err := run("Verify Tailnet membership: "+role, "configure", "tailnet", "join", "--target", role, "--json"); err != nil {
			return err
		}
	}
	cfg = freshConfig(r.env)
	st := r.load()
	_, network, _ := net.ParseCIDR("100.64.0.0/10")
	for _, role := range roles {
		h := cfg.Hub
		if role == "spoke" {
			h = cfg.Spoke
		}
		if !network.Contains(net.ParseIP(h.TailscaleIP)) || cfg.Hub.TailscaleIP == cfg.Spoke.TailscaleIP {
			return errors.New("invalid Tailnet identities")
		}
		if err := run("Pin private key identity: "+role, "configure", "host-key", "trust", "--host", h.TailscaleIP, "--fingerprint", st.FingerprintsTrusted[role]); err != nil {
			return err
		}
	}
	if err := r.recordTailnetIPs(ctx); err != nil {
		return err
	}
	if err := run("Apply Tailnet addresses", "configure", "secrets", "apply", "--target", "hub"); err != nil {
		return err
	}
	if status, err := provision("hub"); err != nil || status != "applied" {
		return errors.New("Hub is still awaiting Tailnet; Spoke blocked")
	}
	if err := run("Prepare sandbox tools", "ssh", "--target", "hub", "cd /opt/aitown && sudo make hub-toolchains-sync"); err != nil {
		return err
	}
	if err := r.complete(PhaseHub); err != nil {
		return err
	}
	if status, err := provision("spoke"); err != nil || status != "applied" {
		return errors.New("Spoke setup incomplete")
	}
	if err := run("Restrict Spoke metrics ingest to Hub", "ssh", "--target", "spoke", "cd /opt/aitown && sudo ansible-playbook -i localhost, -c local --tags nftables -e hub_tailnet_ip="+cfg.Hub.TailscaleIP+" ansible/spoke.yml"); err != nil {
		return err
	}
	if err := run("Apply Spoke profiles", "configure", "secrets", "apply", "--target", "spoke"); err != nil {
		return err
	}
	for _, p := range secrets.Catalog(r.env.RepoRoot) {
		if deferredProfile(p.Name) {
			if info, e := os.Lstat(p.FilePath); e != nil || !info.Mode().IsRegular() {
				if e := r.mutate(func(s *State) { s.DeploymentStep = "awaiting-forge-credentials" }); e != nil {
					return e
				}
				return errors.New("infrastructure applied; waiting for Forgejo credentials. Prepare remaining profiles, review a fresh plan and resume")
			}
		}
	}
	// Argo may need several reconciliation cycles after its private
	// repository credential and the workload secrets have arrived.
	wait, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	for {
		if _, err := r.aitown(wait, nil, "smoke", "--target", "spoke", "--json"); err == nil {
			break
		}
		select {
		case <-wait.Done():
			return errors.New("Spoke did not become healthy before timeout")
		case <-time.After(15 * time.Second):
		}
	}
	if err := run("Verify services", "configure", "verify", "--json"); err != nil {
		return err
	}
	emit(Event{Step: "worker", Line: "Prove gVisor isolation and cleanup"})
	if err := security.ProveWorker(ctx, sshx.NewClient(cfg)); err != nil {
		return err
	}
	if err := r.mutate(func(s *State) {
		s.WorkerEvidence = workerEvidence(cfg, s.FingerprintsTrusted["hub"], rev)
		s.WorkerVerifiedAt = time.Now().Unix()
	}); err != nil {
		return err
	}
	if err := r.complete(PhaseSpoke); err != nil {
		return err
	}
	if lp := r.deployLogPath(); lp != "" {
		_ = os.Remove(lp)
	}
	return r.mutate(func(s *State) { s.DeploymentStep = "" })
}

func deferredProfile(name string) bool {
	return name == "hub-hermes-env" || name == "spoke-woodpecker" || name == "spoke-renovate"
}

func workerEvidence(c config.Config, fp, rev string) string {
	b, _ := json.Marshal([]string{c.Hub.Host, c.Hub.TailscaleIP, c.Provider.HubVPSID, fp, rev})
	return digest(b)
}

// WorkerVerified lets the read-only release check require recent evidence even
// when the broker is idle. It never launches a worker outside an approved apply.
func WorkerVerified(s State, c config.Config, rev string, now time.Time) bool {
	age := now.Sub(time.Unix(s.WorkerVerifiedAt, 0))
	fp := s.FingerprintsTrusted["hub"]
	return gitRevision.MatchString(rev) && reFingerprint.MatchString(fp) && age >= 0 && age < 24*time.Hour && s.WorkerEvidence == workerEvidence(c, fp, rev)
}

// RecordWorkerVerified stores disposable gVisor worker proof evidence for rev
// when both rev and the trusted Hub fingerprint are valid.
func RecordWorkerVerified(configPath string, cfg config.Config, rev string) error {
	rev = strings.TrimSpace(rev)
	if !gitRevision.MatchString(rev) {
		return errors.New("valid Hub git revision is required to record worker proof")
	}
	return updateState(configPath, func(s *State) error {
		fp := s.FingerprintsTrusted["hub"]
		if !reFingerprint.MatchString(fp) {
			return errors.New("trusted Hub SSH fingerprint is required to record worker proof")
		}
		s.WorkerEvidence = workerEvidence(cfg, fp, rev)
		s.WorkerVerifiedAt = time.Now().Unix()
		return nil
	})
}
