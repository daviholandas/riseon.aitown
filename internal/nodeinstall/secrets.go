package nodeinstall

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"
)

var (
	bcryptRE       = regexp.MustCompile(`^\$2[aby]\$1[0-4]\$[./A-Za-z0-9]{53}$`)
	metricsTokenRE = regexp.MustCompile(`^[A-Za-z0-9_-]{32,}$`)
	numericIDRE    = regexp.MustCompile(`^[1-9][0-9]*$`)
	chatIDRE       = regexp.MustCompile(`^-?[0-9]{1,20}$`)
	hex64RE        = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// CmdRunner is a test seam for running external commands (sops, age-keygen, etc.).
type CmdRunner func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (stdout, stderr string, err error)

func defaultCmdRunner(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = env
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if stdin != nil {
		cmd.Stdin = stdin
	}
	err := cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

// CheckSOPSKeyEnv verifies SOPS_AGE_KEY_FILE is set and points to a readable regular file.
func CheckSOPSKeyEnv() (string, error) {
	p := strings.TrimSpace(os.Getenv("SOPS_AGE_KEY_FILE"))
	if p == "" {
		return "", errors.New("SOPS_AGE_KEY_FILE is not set")
	}
	info, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf("SOPS_AGE_KEY_FILE %q is not accessible: %w", p, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("SOPS_AGE_KEY_FILE %q is not a regular file", p)
	}
	return p, nil
}

// DecryptSecrets decrypts secrets.enc.yml strictly into memory (stdout only, never written to disk).
func DecryptSecrets(ctx context.Context, runner CmdRunner, encPath string) (map[string]any, error) {
	if _, err := CheckSOPSKeyEnv(); err != nil {
		return nil, err
	}
	if runner == nil {
		runner = defaultCmdRunner
	}
	stdout, stderr, err := runner(ctx, "sops", []string{"--decrypt", encPath}, nil, nil)
	if err != nil {
		// Never include decrypted stdout in errors.
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("decrypt %s: %s", encPath, msg)
	}
	var out map[string]any
	if err := yaml.Unmarshal([]byte(stdout), &out); err != nil {
		return nil, fmt.Errorf("parse decrypted %s: %w", encPath, err)
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// EncryptSecrets encrypts YAML plaintext from memory (stdin only, never written to disk) into encPath (mode 0600).
func EncryptSecrets(ctx context.Context, runner CmdRunner, encPath string, plaintext []byte) error {
	keyFile, err := CheckSOPSKeyEnv()
	if err != nil {
		return err
	}
	if runner == nil {
		runner = defaultCmdRunner
	}
	pubOut, pubErr, err := runner(ctx, "age-keygen", []string{"-y", keyFile}, nil, nil)
	if err != nil {
		return fmt.Errorf("derive age public key: %w (%s)", err, strings.TrimSpace(pubErr))
	}
	recipient := strings.TrimSpace(pubOut)
	if !strings.HasPrefix(recipient, "age1") {
		return fmt.Errorf("age-keygen returned unexpected public key format")
	}
	args := []string{
		"--encrypt",
		"--age", recipient,
		"--filename-override", encPath,
		"--input-type", "yaml",
		"--output-type", "yaml",
		"/dev/stdin",
	}
	stdout, stderr, err := runner(ctx, "sops", args, bytes.NewReader(plaintext), nil)
	if err != nil {
		return fmt.Errorf("sops encrypt %s: %w (%s)", encPath, err, strings.TrimSpace(stderr))
	}
	return atomicWrite0600(encPath, []byte(stdout))
}

func secString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func secMap(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	sub, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return sub
}

func parseDotenvLines(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out
}

func formatDotenv(keys []string, vals map[string]string) string {
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(vals[k])
		b.WriteByte('\n')
	}
	// Preserve any extra keys not in the canonical order.
	seen := map[string]bool{}
	for _, k := range keys {
		seen[k] = true
	}
	for k, v := range vals {
		if !seen[k] {
			b.WriteString(k)
			b.WriteByte('=')
			b.WriteString(v)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// ValidateSecrets checks every required secret name for server and returns all problems (NAMES only, never values!).
func ValidateSecrets(server string, inv *Inventory, sec map[string]any) []Problem {
	var probs []Problem
	add := func(check, msg, fix string) {
		probs = append(probs, Problem{Check: check, Message: msg, Fix: fix})
	}
	fixCmd := fmt.Sprintf("run `aitown node secrets %s`", server)

	if sec == nil {
		add("secrets", "secrets file is empty or unreadable", fixCmd)
		return probs
	}

	validateRestic := func(key string) {
		raw := secString(sec, key)
		if raw == "" {
			add("secrets."+key, key+" is missing or empty", fixCmd)
			return
		}
		kv := parseDotenvLines(raw)
		for _, rk := range []string{"RESTIC_REPOSITORY", "RESTIC_PASSWORD"} {
			if kv[rk] == "" {
				add("secrets."+key+"."+rk, fmt.Sprintf("%s.%s is missing or empty", key, rk), fixCmd)
			}
		}
		// Require S3 credentials only for S3 repositories (rest: / local paths do not use them).
		if strings.HasPrefix(kv["RESTIC_REPOSITORY"], "s3:") {
			for _, rk := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
				if kv[rk] == "" {
					add("secrets."+key+"."+rk, fmt.Sprintf("%s.%s is missing or empty for S3 repository", key, rk), fixCmd)
				}
			}
		}
	}

	switch server {
	case ServerBright:
		if secString(sec, "bright_cloudflare_dns_token") == "" {
			add("secrets.bright_cloudflare_dns_token", "bright_cloudflare_dns_token is missing or empty", fixCmd+" (Zone:Read + DNS:Edit token for the zone)")
		}
		if secString(sec, "metrics_token") == "" {
			add("secrets.metrics_token", "metrics_token is missing or empty", fixCmd)
		}
		validateRestic("bright_restic_env")

		if inv != nil && inv.Bool("bright_factory_enabled") {
			de := secMap(sec, "bright_dispatcher_env")
			if appID := secString(de, "DISPATCHER_APP_ID"); !numericIDRE.MatchString(appID) {
				add("secrets.bright_dispatcher_env.DISPATCHER_APP_ID", "DISPATCHER_APP_ID is missing or not numeric", fixCmd)
			}
			if instID := secString(de, "DISPATCHER_INSTALLATION_ID"); !numericIDRE.MatchString(instID) {
				add("secrets.bright_dispatcher_env.DISPATCHER_INSTALLATION_ID", "DISPATCHER_INSTALLATION_ID is missing or not numeric", fixCmd)
			}
			if pw := secString(de, "DISPATCHER_PASSWORD_HASH"); !bcryptRE.MatchString(pw) {
				add("secrets.bright_dispatcher_env.DISPATCHER_PASSWORD_HASH", "DISPATCHER_PASSWORD_HASH is missing or not a bcrypt hash (cost 10-14)", fixCmd)
			}
			if mt := secString(de, "DISPATCHER_METRICS_TOKEN"); !metricsTokenRE.MatchString(mt) {
				add("secrets.bright_dispatcher_env.DISPATCHER_METRICS_TOKEN", "DISPATCHER_METRICS_TOKEN is missing or shorter than 32 characters", fixCmd)
			}
			if pem := secString(sec, "bright_dispatcher_github_app_key"); !strings.Contains(pem, "PRIVATE KEY-----") {
				add("secrets.bright_dispatcher_github_app_key", "bright_dispatcher_github_app_key is missing or not a PEM private key", fixCmd)
			}
			if inv.Bool("bright_notifications_enabled") {
				gw := secMap(sec, "bright_gateway_env")
				if secString(gw, "TELEGRAM_BOT_TOKEN") == "" {
					add("secrets.bright_gateway_env.TELEGRAM_BOT_TOKEN", "TELEGRAM_BOT_TOKEN is required when bright_notifications_enabled is true", fixCmd)
				}
				ne := secMap(sec, "bright_notify_env")
				chatID := secString(ne, "TELEGRAM_CHAT_ID")
				if !chatIDRE.MatchString(chatID) || chatID == "0" || chatID == "-0" {
					add("secrets.bright_notify_env.TELEGRAM_CHAT_ID", "TELEGRAM_CHAT_ID is missing or not a numeric chat id", fixCmd)
				}
			}
		}
		if inv != nil && inv.Bool("bright_watchdog_enabled") {
			if k := secString(sec, "bright_watchdog_send_key"); !hex64RE.MatchString(k) {
				add("secrets.bright_watchdog_send_key", "bright_watchdog_send_key is missing or not 32-byte lowercase hex", fixCmd+" (must also be set in the watchdog Worker)")
			}
		}

	case ServerHandover:
		if !strings.Contains(secString(sec, "handover_sops_age_key"), "AGE-SECRET-KEY-") {
			add("secrets.handover_sops_age_key", "handover_sops_age_key is missing or not an age secret key", fixCmd)
		}
		if secString(sec, "handover_metrics_token") == "" {
			add("secrets.handover_metrics_token", "handover_metrics_token is missing or empty", fixCmd+" (must match bright metrics_token)")
		}
		if secString(sec, "handover_cloudflare_dns_token") == "" {
			add("secrets.handover_cloudflare_dns_token", "handover_cloudflare_dns_token is missing or empty", fixCmd)
		}
		validateRestic("handover_restic_env")
		if inv != nil && inv.Bool("handover_watchdog_enabled") {
			if k := secString(sec, "handover_watchdog_send_key"); !hex64RE.MatchString(k) {
				add("secrets.handover_watchdog_send_key", "handover_watchdog_send_key is missing or not 32-byte lowercase hex", fixCmd)
			}
		}
		// Note: tailscale_authkey is NOT required in secrets.enc.yml; install creates it on bright automatically.
	}
	return probs
}

func randomHex(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// SecretsOptions configures SetupSecrets.
type SecretsOptions struct {
	Server         string
	ConfigDir      string
	SiblingDir     string // optional other server dir to reuse shared metrics_token
	NonInteractive bool
	In             io.Reader
	Out            io.Writer
	Runner         CmdRunner
	// ReadSecret prompts without echo; defaults to stty -echo when stdin is a terminal.
	ReadSecret func(prompt string) (string, error)
}

// SecretsResult reports only key names (never values).
type SecretsResult struct {
	Path              string   `json:"path"`
	Generated         []string `json:"generated,omitempty"`
	Prompted          []string `json:"prompted,omitempty"`
	Kept              []string `json:"kept,omitempty"`
	ReusedFromSibling []string `json:"reused_from_sibling,omitempty"`
	NodeAgePublicKey  string   `json:"node_age_public_key,omitempty"`
}

// SetupSecrets asks without echo for human-only missing values, generates random keys, keeps existing values,
// and writes secrets.enc.yml without plaintext ever touching disk.
func SetupSecrets(ctx context.Context, opts SecretsOptions) (SecretsResult, error) {
	if err := ValidateServerName(opts.Server); err != nil {
		return SecretsResult{}, err
	}
	if _, err := CheckSOPSKeyEnv(); err != nil {
		return SecretsResult{}, err
	}
	if opts.Runner == nil {
		opts.Runner = defaultCmdRunner
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.In == nil {
		opts.In = os.Stdin
	}
	readSecret := opts.ReadSecret
	if readSecret == nil {
		readSecret = func(prompt string) (string, error) {
			return readHiddenLine(opts.In, opts.Out, prompt)
		}
	}

	invPath, encPath := Paths(opts.ConfigDir)
	inv, _ := LoadInventory(opts.Server, invPath) // optional during initial setup

	sec := map[string]any{}
	if _, err := os.Stat(encPath); err == nil {
		existing, err := DecryptSecrets(ctx, opts.Runner, encPath)
		if err != nil {
			return SecretsResult{}, err
		}
		sec = existing
	}

	res := SecretsResult{Path: encPath}
	keepOrGen := func(name string, cur string, gen func() (string, error)) (string, error) {
		if cur != "" {
			res.Kept = append(res.Kept, name)
			return cur, nil
		}
		v, err := gen()
		if err != nil {
			return "", err
		}
		res.Generated = append(res.Generated, name)
		return v, nil
	}
	promptIfMissing := func(name string, cur string, label string, required bool) (string, error) {
		if cur != "" {
			res.Kept = append(res.Kept, name)
			return cur, nil
		}
		if opts.NonInteractive {
			return "", nil
		}
		val, err := readSecret(label + ": ")
		if err != nil {
			return "", err
		}
		val = strings.TrimSpace(val)
		if val == "" && required {
			return "", fmt.Errorf("%s is required", name)
		}
		if val != "" {
			res.Prompted = append(res.Prompted, name)
		}
		return val, nil
	}

	// Shared metrics_token lookup from sibling server.
	siblingMetricsToken := func(siblingKey string) string {
		if opts.SiblingDir == "" {
			return ""
		}
		_, sibEnc := Paths(opts.SiblingDir)
		if _, err := os.Stat(sibEnc); err != nil {
			return ""
		}
		sib, err := DecryptSecrets(ctx, opts.Runner, sibEnc)
		if err != nil {
			return ""
		}
		return secString(sib, siblingKey)
	}

	handleRestic := func(field string, defaultRepo string) error {
		raw := secString(sec, field)
		kv := parseDotenvLines(raw)
		repo, err := promptIfMissing(field+".RESTIC_REPOSITORY", kv["RESTIC_REPOSITORY"],
			fmt.Sprintf("%s RESTIC_REPOSITORY (example: %s)", field, defaultRepo), true)
		if err != nil {
			return err
		}
		kv["RESTIC_REPOSITORY"] = repo
		pw, err := keepOrGen(field+".RESTIC_PASSWORD", kv["RESTIC_PASSWORD"], func() (string, error) { return randomHex(32) })
		if err != nil {
			return err
		}
		kv["RESTIC_PASSWORD"] = pw
		if strings.HasPrefix(repo, "s3:") {
			ak, err := promptIfMissing(field+".AWS_ACCESS_KEY_ID", kv["AWS_ACCESS_KEY_ID"], field+" AWS_ACCESS_KEY_ID", true)
			if err != nil {
				return err
			}
			sk, err := promptIfMissing(field+".AWS_SECRET_ACCESS_KEY", kv["AWS_SECRET_ACCESS_KEY"], field+" AWS_SECRET_ACCESS_KEY", true)
			if err != nil {
				return err
			}
			kv["AWS_ACCESS_KEY_ID"] = ak
			kv["AWS_SECRET_ACCESS_KEY"] = sk
		}
		sec[field] = formatDotenv([]string{"RESTIC_REPOSITORY", "RESTIC_PASSWORD", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, kv)
		return nil
	}

	switch opts.Server {
	case ServerBright:
		cf, err := promptIfMissing("bright_cloudflare_dns_token", secString(sec, "bright_cloudflare_dns_token"),
			"Cloudflare DNS token (Zone:Read, DNS:Edit for the zone)", true)
		if err != nil {
			return SecretsResult{}, err
		}
		sec["bright_cloudflare_dns_token"] = cf

		mt := secString(sec, "metrics_token")
		if mt != "" {
			res.Kept = append(res.Kept, "metrics_token")
		} else if sib := siblingMetricsToken("handover_metrics_token"); sib != "" {
			mt = sib
			res.ReusedFromSibling = append(res.ReusedFromSibling, "metrics_token")
		} else {
			mt, err = randomHex(32)
			if err != nil {
				return SecretsResult{}, err
			}
			res.Generated = append(res.Generated, "metrics_token")
		}
		sec["metrics_token"] = mt

		if err := handleRestic("bright_restic_env", "s3:https://s3.example.com/bucket/bright"); err != nil {
			return SecretsResult{}, err
		}

		// Phase 2 factory settings when enabled in inventory.
		if inv != nil && inv.Bool("bright_factory_enabled") {
			de := secMap(sec, "bright_dispatcher_env")
			if de == nil {
				de = map[string]any{}
			}
			appID, err := promptIfMissing("bright_dispatcher_env.DISPATCHER_APP_ID", secString(de, "DISPATCHER_APP_ID"),
				"GitHub App ID (numeric)", true)
			if err != nil {
				return SecretsResult{}, err
			}
			de["DISPATCHER_APP_ID"] = appID

			instID, err := promptIfMissing("bright_dispatcher_env.DISPATCHER_INSTALLATION_ID", secString(de, "DISPATCHER_INSTALLATION_ID"),
				"GitHub App Installation ID (numeric)", true)
			if err != nil {
				return SecretsResult{}, err
			}
			de["DISPATCHER_INSTALLATION_ID"] = instID

			if curHash := secString(de, "DISPATCHER_PASSWORD_HASH"); curHash != "" {
				res.Kept = append(res.Kept, "bright_dispatcher_env.DISPATCHER_PASSWORD_HASH")
			} else if !opts.NonInteractive {
				pw, err := readSecret("Dashboard owner password (will be bcrypt-hashed, cost 12): ")
				if err != nil {
					return SecretsResult{}, err
				}
				if strings.TrimSpace(pw) == "" {
					return SecretsResult{}, errors.New("dashboard password is required")
				}
				hashed, err := bcrypt.GenerateFromPassword([]byte(pw), 12)
				if err != nil {
					return SecretsResult{}, fmt.Errorf("hash dashboard password: %w", err)
				}
				de["DISPATCHER_PASSWORD_HASH"] = string(hashed)
				res.Prompted = append(res.Prompted, "bright_dispatcher_env.DISPATCHER_PASSWORD_HASH")
			}

			dmt, err := keepOrGen("bright_dispatcher_env.DISPATCHER_METRICS_TOKEN", secString(de, "DISPATCHER_METRICS_TOKEN"),
				func() (string, error) { return randomHex(32) })
			if err != nil {
				return SecretsResult{}, err
			}
			de["DISPATCHER_METRICS_TOKEN"] = dmt
			sec["bright_dispatcher_env"] = de

			if curPEM := secString(sec, "bright_dispatcher_github_app_key"); curPEM != "" {
				res.Kept = append(res.Kept, "bright_dispatcher_github_app_key")
			} else if !opts.NonInteractive {
				pemPath, err := readSecret("Path to GitHub App private key PEM file (read into memory only): ")
				if err != nil {
					return SecretsResult{}, err
				}
				pemPath = strings.TrimSpace(pemPath)
				if pemPath == "" {
					return SecretsResult{}, errors.New("bright_dispatcher_github_app_key PEM path is required")
				}
				rawPEM, err := os.ReadFile(pemPath)
				if err != nil {
					return SecretsResult{}, fmt.Errorf("read PEM file %q: %w", pemPath, err)
				}
				if !strings.Contains(string(rawPEM), "PRIVATE KEY-----") {
					return SecretsResult{}, errors.New("file does not contain a PEM private key")
				}
				sec["bright_dispatcher_github_app_key"] = string(rawPEM)
				res.Prompted = append(res.Prompted, "bright_dispatcher_github_app_key")
			}

			gw := secMap(sec, "bright_gateway_env")
			if gw == nil {
				gw = map[string]any{}
			}
			for _, k := range []string{
				"ANTHROPIC_API_KEY",
				"OPENAI_API_KEY",
				"KILOCODE_API_KEY",
				"MINIMAX_API_KEY",
				"ZAI_API_KEY",
				"GOOGLE_API_KEY",
				"TELEGRAM_BOT_TOKEN",
				"FIRECRAWL_API_KEY",
			} {
				required := k == "TELEGRAM_BOT_TOKEN" && inv.Bool("bright_notifications_enabled")
				v, err := promptIfMissing("bright_gateway_env."+k, secString(gw, k),
					fmt.Sprintf("%s (optional, Enter to skip)", k), required)
				if err != nil {
					return SecretsResult{}, err
				}
				if v != "" {
					gw[k] = v
				}
			}
			sec["bright_gateway_env"] = gw

			if inv.Bool("bright_notifications_enabled") {
				ne := secMap(sec, "bright_notify_env")
				if ne == nil {
					ne = map[string]any{}
				}
				chat, err := promptIfMissing("bright_notify_env.TELEGRAM_CHAT_ID", secString(ne, "TELEGRAM_CHAT_ID"),
					"Telegram owner chat ID (numeric)", true)
				if err != nil {
					return SecretsResult{}, err
				}
				ne["TELEGRAM_CHAT_ID"] = chat
				sec["bright_notify_env"] = ne
			}
		}
		if inv != nil && inv.Bool("bright_watchdog_enabled") {
			wk, err := keepOrGen("bright_watchdog_send_key", secString(sec, "bright_watchdog_send_key"),
				func() (string, error) { return randomHex(32) })
			if err != nil {
				return SecretsResult{}, err
			}
			sec["bright_watchdog_send_key"] = wk
		}

	case ServerHandover:
		if cur := secString(sec, "handover_sops_age_key"); cur != "" {
			res.Kept = append(res.Kept, "handover_sops_age_key")
		} else {
			out, errOut, err := opts.Runner(ctx, "age-keygen", nil, nil, nil)
			if err != nil {
				return SecretsResult{}, fmt.Errorf("generate node age key: %w (%s)", err, strings.TrimSpace(errOut))
			}
			var secretLine, pubLine string
			for _, line := range strings.Split(out, "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "AGE-SECRET-KEY-") {
					secretLine = trimmed
				} else if strings.HasPrefix(trimmed, "# public key: ") {
					pubLine = strings.TrimPrefix(trimmed, "# public key: ")
				}
			}
			if secretLine == "" {
				return SecretsResult{}, errors.New("age-keygen output contained no secret key")
			}
			sec["handover_sops_age_key"] = secretLine
			res.Generated = append(res.Generated, "handover_sops_age_key")
			res.NodeAgePublicKey = pubLine
		}

		mt := secString(sec, "handover_metrics_token")
		var err error
		if mt != "" {
			res.Kept = append(res.Kept, "handover_metrics_token")
		} else if sib := siblingMetricsToken("metrics_token"); sib != "" {
			mt = sib
			res.ReusedFromSibling = append(res.ReusedFromSibling, "handover_metrics_token")
		} else {
			mt, err = randomHex(32)
			if err != nil {
				return SecretsResult{}, err
			}
			res.Generated = append(res.Generated, "handover_metrics_token")
		}
		sec["handover_metrics_token"] = mt

		cf, err := promptIfMissing("handover_cloudflare_dns_token", secString(sec, "handover_cloudflare_dns_token"),
			"Cloudflare DNS token (Zone:Read, DNS:Edit for the zone)", true)
		if err != nil {
			return SecretsResult{}, err
		}
		sec["handover_cloudflare_dns_token"] = cf

		gt, err := promptIfMissing("handover_git_access_token", secString(sec, "handover_git_access_token"),
			"GitHub deploy repo read-only token (optional for public repo, Enter to skip)", false)
		if err != nil {
			return SecretsResult{}, err
		}
		sec["handover_git_access_token"] = gt

		ru, err := promptIfMissing("handover_registry_user", secString(sec, "handover_registry_user"),
			"GHCR registry username (optional for public images, Enter to skip)", false)
		if err != nil {
			return SecretsResult{}, err
		}
		sec["handover_registry_user"] = ru

		rt, err := promptIfMissing("handover_registry_token", secString(sec, "handover_registry_token"),
			"GHCR registry read:packages token (optional for public images, Enter to skip)", false)
		if err != nil {
			return SecretsResult{}, err
		}
		sec["handover_registry_token"] = rt

		if err := handleRestic("handover_restic_env", "s3:https://s3.example.com/bucket/handover"); err != nil {
			return SecretsResult{}, err
		}

		if inv != nil && inv.Bool("handover_watchdog_enabled") {
			wk, err := keepOrGen("handover_watchdog_send_key", secString(sec, "handover_watchdog_send_key"),
				func() (string, error) { return randomHex(32) })
			if err != nil {
				return SecretsResult{}, err
			}
			sec["handover_watchdog_send_key"] = wk
		}
	}

	plaintext, err := yaml.Marshal(sec)
	if err != nil {
		return SecretsResult{}, fmt.Errorf("marshal secrets: %w", err)
	}
	if err := EncryptSecrets(ctx, opts.Runner, encPath, plaintext); err != nil {
		return SecretsResult{}, err
	}

	if opts.NonInteractive {
		if probs := ValidateSecrets(opts.Server, inv, sec); len(probs) > 0 {
			var msgs []string
			for _, p := range probs {
				msgs = append(msgs, p.Check)
			}
			return res, fmt.Errorf("missing or invalid required secrets: %s", strings.Join(msgs, ", "))
		}
	}
	return res, nil
}

// readHiddenLine reads one line from in with terminal echo disabled when possible.
func readHiddenLine(in io.Reader, out io.Writer, prompt string) (string, error) {
	fmt.Fprint(out, prompt)
	isTTY := false
	if f, ok := in.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
			isTTY = true
		}
	}
	if isTTY {
		_ = setEcho(in.(*os.File), false)
		defer func() {
			_ = setEcho(in.(*os.File), true)
			fmt.Fprintln(out)
		}()
	}
	r := bufio.NewReader(in)
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func setEcho(tty *os.File, on bool) error {
	mode := "-echo"
	if on {
		mode = "echo"
	}
	cmd := exec.Command("stty", mode)
	cmd.Stdin = tty
	return cmd.Run()
}
