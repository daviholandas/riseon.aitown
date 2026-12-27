package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/daviholandas/riseon.aitown/internal/housekeeper"
	"github.com/daviholandas/riseon.aitown/internal/readiness"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
	"github.com/daviholandas/riseon.aitown/skills"
)

const (
	ompCaptureTailBytes        = 32 * 1024
	defaultHubHousekeeperHome  = "/var/lib/aitown-housekeeper"
	hubHousekeeperShellCmd     = "sudo /usr/local/sbin/aitown-housekeeper-shell"
	envHousekeeperLocal        = "AITOWN_HOUSEKEEPER_LOCAL"
	envHousekeeperRepoDir      = "AITOWN_HOUSEKEEPER_REPO_DIR"
	envHousekeeperWorktreeRoot = "AITOWN_HOUSEKEEPER_WORKTREE_ROOT"
)

var (
	safeProviderRE   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	safeModelArgRE   = regexp.MustCompile(`^[A-Za-z0-9._/:=-]+$`)
	hubShellBotApply = "sudo -n systemctl daemon-reload && sudo -n systemctl enable --now aitown-housekeeper-bot.service && sudo -n systemctl restart aitown-housekeeper-bot.service"
)

// hkOpsDeps holds testable seams for the lean Hub-hosted Housekeeper CLI commands.
type hkOpsDeps struct {
	loadClient           func() (*sshx.Client, string, error)
	runDoctor            func(ctx context.Context, client *sshx.Client, target string) readiness.Report
	fetchDefects         func(ctx context.Context, client *sshx.Client, includeClosed bool) ([]housekeeper.Defect, error)
	fetchDefect          func(ctx context.Context, client *sshx.Client, id string) (housekeeper.Defect, error)
	fetchHubPs           func(ctx context.Context, client *sshx.Client) ([]housekeeper.ContainerStatus, error)
	fetchHubLogs         func(ctx context.Context, client *sshx.Client, container string, tail int) (string, error)
	fetchLocalStatus     func(ctx context.Context, sockPath, target string) (readiness.Report, error)
	fetchLocalDefects    func(ctx context.Context, sockPath string, includeClosed bool) ([]housekeeper.Defect, error)
	fetchLocalDefect     func(ctx context.Context, sockPath, id string) (housekeeper.Defect, error)
	fetchLocalContainers func(ctx context.Context, sockPath string) ([]housekeeper.ContainerStatus, error)
	fetchLocalLogs       func(ctx context.Context, sockPath, container string, tail int) (string, error)
	fetchRemoteApply     func(ctx context.Context, client *sshx.Client, execute bool) (housekeeper.ApplyPlan, error)
	fetchLocalApply      func(ctx context.Context, sockPath, action string) (housekeeper.ApplyPlan, error)
	resolveCreds         func(ctx context.Context, repoDir string) (housekeeper.TelegramCreds, error)
	loadHubConfig        func(path string) (housekeeper.HubRuntimeConfig, error)
	resolveAllowedUsers  func(creds housekeeper.TelegramCreds) (map[int64]struct{}, error)
	sendTelegram         func(ctx context.Context, creds housekeeper.TelegramCreds, msg housekeeper.NotifyMessage) error
	lookPath             func(name string) (string, error)
	runOMP               func(ctx context.Context, dir, bin string, args, env []string) error
	runOMPCapture        func(ctx context.Context, dir, bin string, args, env []string) (string, error)
	runBot               func(ctx context.Context, bot *housekeeper.Bot) error
	readSkillText        func() (string, error)
	verifyBotToken       func(ctx context.Context, token string) (housekeeper.BotIdentity, error)
	verifyGHToken        func(ctx context.Context, repoURL, token string) error
	discoverChat         func(ctx context.Context, token string, wait time.Duration) (housekeeper.DiscoveredChat, error)
	checkNotHermes       func(ctx context.Context, repoDir, token string) error
	saveHubSecret        func(ctx context.Context, repoDir, ageRecipient string, in housekeeper.HubSecretInput) (string, error)
	applyHubSecret       func(ctx context.Context, client *sshx.Client, repoDir string) error
	registerBotCmds      func(ctx context.Context, token string) error
	resolveAgeRecip      func(flagAge string) (string, error)
	readTokenPrompt      func(label string) (string, error)
	execInteractiveSSH   func(ctx context.Context, client *sshx.Client, remoteCmd string) error
	streamSSH            func(ctx context.Context, client *sshx.Client, stdout, stderr io.Writer, remoteCmd string) error
	prepareWorktree      func(ctx context.Context, repoDir, worktreeRoot, repoURL string, childEnv []string) (string, func(), error)
	getenv               func(string) string
	fetchLocalInspect    func(ctx context.Context, sockPath string, args []string) (string, error)
	fetchRemoteInspect   func(ctx context.Context, client *sshx.Client, args []string) (string, error)
	fetchLocalOps        func(ctx context.Context, sockPath string, args []string) (string, error)
	fetchRemoteOps       func(ctx context.Context, client *sshx.Client, args []string) (string, error)
}

var hkOps = defaultHkOpsDeps()

func defaultHkOpsDeps() hkOpsDeps {
	return hkOpsDeps{
		loadClient: func() (*sshx.Client, string, error) {
			client, _, err := loadClient()
			return client, "", err
		},
		runDoctor:            readiness.Doctor,
		fetchDefects:         housekeeper.FetchDefects,
		fetchDefect:          housekeeper.FetchDefect,
		fetchHubPs:           housekeeper.FetchHubContainers,
		fetchHubLogs:         housekeeper.FetchHubLogs,
		fetchLocalStatus:     housekeeper.FetchLocalStatus,
		fetchLocalDefects:    housekeeper.FetchLocalDefects,
		fetchLocalDefect:     housekeeper.FetchLocalDefect,
		fetchLocalContainers: housekeeper.FetchLocalContainers,
		fetchLocalLogs:       housekeeper.FetchLocalLogs,
		fetchRemoteApply:     housekeeper.FetchRemoteApply,
		fetchLocalInspect:    housekeeper.FetchLocalInspect,
		fetchRemoteInspect:   housekeeper.FetchRemoteInspect,
		fetchLocalOps:        housekeeper.OpsQuery,
		fetchRemoteOps:       housekeeper.FetchRemoteOps,
		fetchLocalApply:      housekeeper.ApplyQuery,
		resolveCreds: func(ctx context.Context, repoDir string) (housekeeper.TelegramCreds, error) {
			return housekeeper.ResolveTelegramCreds(ctx, repoDir, nil, os.Getenv)
		},
		loadHubConfig: housekeeper.LoadHubCredentialFile,
		resolveAllowedUsers: func(creds housekeeper.TelegramCreds) (map[int64]struct{}, error) {
			return housekeeper.ResolveAllowedUsers(creds, os.Getenv)
		},
		sendTelegram: func(ctx context.Context, creds housekeeper.TelegramCreds, msg housekeeper.NotifyMessage) error {
			return housekeeper.SendTelegram(ctx, nil, housekeeper.DefaultTelegramAPIBase, creds, msg)
		},
		lookPath: func(name string) (string, error) {
			if name == "omp" {
				return resolveOMPBinary()
			}
			return exec.LookPath(name)
		},
		runOMP: func(_ context.Context, dir, bin string, args, env []string) error {
			cmd := exec.Command(bin, args...)
			cmd.Dir = dir
			if len(env) > 0 {
				cmd.Env = env
			}
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			signal.Ignore(os.Interrupt)
			defer signal.Reset(os.Interrupt)
			return cmd.Run()
		},
		runOMPCapture: func(ctx context.Context, dir, bin string, args, env []string) (string, error) {
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Dir = dir
			if len(env) > 0 {
				cmd.Env = env
			}
			cmd.WaitDelay = 5 * time.Second
			buf := newCappedTailBuffer(ompCaptureTailBytes)
			cmd.Stdout = buf
			cmd.Stderr = buf
			err := cmd.Run()
			return buf.String(), err
		},
		runBot: func(ctx context.Context, bot *housekeeper.Bot) error {
			return bot.Run(ctx)
		},
		readSkillText: func() (string, error) {
			raw, err := skills.FS.ReadFile("aitown-housekeeper/SKILL.md")
			return string(raw), err
		},
		verifyBotToken: func(ctx context.Context, token string) (housekeeper.BotIdentity, error) {
			return housekeeper.VerifyBotToken(ctx, nil, housekeeper.DefaultTelegramAPIBase, token)
		},
		verifyGHToken: func(ctx context.Context, repoURL, token string) error {
			return housekeeper.ValidateHousekeeperGHToken(ctx, nil, housekeeper.DefaultGitHubAPIBase, repoURL, token)
		},
		discoverChat: func(ctx context.Context, token string, wait time.Duration) (housekeeper.DiscoveredChat, error) {
			return housekeeper.DiscoverOperatorChat(ctx, nil, housekeeper.DefaultTelegramAPIBase, token, wait)
		},
		checkNotHermes: func(ctx context.Context, repoDir, token string) error {
			return housekeeper.CheckNotHermesBotToken(ctx, repoDir, nil, token)
		},
		saveHubSecret: func(ctx context.Context, repoDir, ageRecipient string, in housekeeper.HubSecretInput) (string, error) {
			return housekeeper.SaveHubSecret(ctx, repoDir, nil, ageRecipient, in)
		},
		applyHubSecret: func(ctx context.Context, client *sshx.Client, repoDir string) error {
			if _, err := secrets.Apply(ctx, nil, client, "hub", repoDir, false); err != nil {
				return err
			}
			if _, err := client.Run(ctx, sshx.TargetHub, hubShellBotApply); err != nil {
				return fmt.Errorf("enable aitown-housekeeper-bot.service on Hub: %w", err)
			}
			return nil
		},
		registerBotCmds: func(ctx context.Context, token string) error {
			return housekeeper.RegisterBotCommands(ctx, nil, housekeeper.DefaultTelegramAPIBase, token)
		},
		resolveAgeRecip: resolveAgeRecipient,
		readTokenPrompt: func(label string) (string, error) {
			p := newTerminalPromptIO()
			if !p.IsTTY() {
				return "", errors.New("interactive TTY required (or pass token via stdin flag)")
			}
			return p.ReadSecret(label)
		},
		execInteractiveSSH: func(ctx context.Context, client *sshx.Client, remoteCmd string) error {
			return client.ExecInteractive(ctx, sshx.TargetHub, remoteCmd)
		},
		streamSSH: func(ctx context.Context, client *sshx.Client, stdout, stderr io.Writer, remoteCmd string) error {
			return client.RunStream(ctx, sshx.TargetHub, stdout, stderr, remoteCmd)
		},
		prepareWorktree: prepareEphemeralWorktree,
		getenv:          os.Getenv,
	}
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	return runtime.GOOS == "windows" || st.Mode()&0o111 != 0
}

func isMiseShim(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	base := strings.ToLower(filepath.Base(resolved))
	return base == "mise" || base == "mise.exe"
}

// resolveOMPBinary prefers a real standalone `omp` binary over an unconfigured mise shim.
func resolveOMPBinary() (string, error) {
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, ".local", "bin", "omp")
		if runtime.GOOS == "windows" {
			cand += ".exe"
		}
		if isExecutableFile(cand) && !isMiseShim(cand) {
			return cand, nil
		}
	}
	binName := "omp"
	if runtime.GOOS == "windows" {
		binName = "omp.exe"
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, binName)
		if isExecutableFile(cand) && !isMiseShim(cand) {
			return cand, nil
		}
	}
	return exec.LookPath("omp")
}

// buildOMPChildEnv constructs a strict allowlist environment for `omp` and git subprocesses.
// TELEGRAM_BOT_TOKEN, AITOWN_HOUSEKEEPER_TELEGRAM_BOT_TOKEN, CREDENTIALS_DIRECTORY, SOPS_AGE_KEY_FILE,
// and any unrelated parent secrets are NEVER passed to the agent process.
func buildOMPChildEnv(cfg housekeeper.HubRuntimeConfig, home, user, pathEnv, sockPath string) []string {
	if strings.TrimSpace(home) == "" {
		home = defaultHubHousekeeperHome
	}
	if strings.TrimSpace(user) == "" {
		user = "aitown-hk"
	}
	if strings.TrimSpace(pathEnv) == "" {
		pathEnv = "/usr/local/bin:/usr/bin:/bin"
	}
	if strings.TrimSpace(sockPath) == "" {
		sockPath = housekeeper.DefaultInspectSockPath
	}
	env := []string{
		"HOME=" + home,
		"USER=" + user,
		"LOGNAME=" + user,
		"PATH=" + pathEnv,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"TERM=xterm-256color",
		"TMPDIR=/tmp",
		"GOMAXPROCS=1",
		"CGO_ENABLED=0",
		envHousekeeperLocal + "=1",
		housekeeper.EnvInspectSockPath + "=" + sockPath,
		housekeeper.EnvOpsSockPath + "=" + housekeeper.ResolveOpsSockPath(hkOps.getenv),
		housekeeper.EnvApplySockPath + "=" + housekeeper.ResolveApplySockPath(hkOps.getenv),
		"GIT_TERMINAL_PROMPT=0",
	}
	if tok := strings.TrimSpace(cfg.GHToken); tok != "" {
		env = append(env, "GH_TOKEN="+tok)
	}
	if name := strings.TrimSpace(cfg.GitAuthorName); name != "" {
		env = append(env, "GIT_AUTHOR_NAME="+name, "GIT_COMMITTER_NAME="+name)
	}
	if email := strings.TrimSpace(cfg.GitAuthorEmail); email != "" {
		env = append(env, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_EMAIL="+email)
	}
	return env
}

func runGitEnv(ctx context.Context, env []string, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = env
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s failed: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// prepareEphemeralWorktree clones repoURL (if missing), fetches origin/main, and checks out a fresh
// detached git worktree under worktreeRoot so `omp` never mutates the shared mirror or another session.
func prepareEphemeralWorktree(ctx context.Context, repoDir, worktreeRoot, repoURL string, childEnv []string) (string, func(), error) {
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); errors.Is(err, os.ErrNotExist) {
		if strings.TrimSpace(repoURL) == "" {
			return "", nil, errors.New("Housekeeper mirror repo missing and HOUSEKEEPER_REPO_URL is empty")
		}
		if err := housekeeper.ValidateRepoURL(repoURL); err != nil {
			return "", nil, err
		}
		if err := os.MkdirAll(filepath.Dir(repoDir), 0o700); err != nil {
			return "", nil, err
		}
		if err := runGitEnv(ctx, childEnv, "", "clone", "--branch", "main", "--single-branch", repoURL, repoDir); err != nil {
			return "", nil, err
		}
	}
	if err := runGitEnv(ctx, childEnv, repoDir, "fetch", "--prune", "origin", "main"); err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(worktreeRoot, 0o700); err != nil {
		return "", nil, fmt.Errorf("create worktree root: %w", err)
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	wtPath := filepath.Join(worktreeRoot, fmt.Sprintf("work-%d-%s", time.Now().UTC().Unix(), hex.EncodeToString(rnd[:])))
	if err := runGitEnv(ctx, childEnv, repoDir, "worktree", "add", "--detach", wtPath, "origin/main"); err != nil {
		return "", nil, err
	}
	cleanup := func() {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = runGitEnv(cctx, childEnv, repoDir, "worktree", "remove", "--force", wtPath)
		_ = runGitEnv(cctx, childEnv, repoDir, "worktree", "prune")
		_ = os.RemoveAll(wtPath)
	}
	return wtPath, cleanup, nil
}

func defaultRepoURL(repoDir string) string {
	out, err := exec.Command("git", "-C", repoDir, "remote", "get-url", "origin").Output()
	if err != nil {
		return ""
	}
	raw := strings.TrimSpace(string(out))
	if strings.HasPrefix(raw, "git@github.com:") {
		raw = "https://github.com/" + strings.TrimPrefix(raw, "git@github.com:")
	}
	if housekeeper.ValidateRepoURL(raw) != nil {
		return ""
	}
	return raw
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isLocalHubMode(flagLocal bool) bool {
	if flagLocal {
		return true
	}
	if hkOps.getenv == nil {
		return false
	}
	if strings.TrimSpace(hkOps.getenv(envHousekeeperLocal)) == "1" {
		return true
	}
	return strings.TrimSpace(hkOps.getenv("CREDENTIALS_DIRECTORY")) != ""
}

func hubPathsFromEnv() (repoDir, worktreeRoot, home, user, sockPath string) {
	getenv := hkOps.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	home = strings.TrimSpace(getenv("HOME"))
	if home == "" {
		home = defaultHubHousekeeperHome
	}
	user = strings.TrimSpace(getenv("USER"))
	if user == "" {
		user = "aitown-hk"
	}
	repoDir = strings.TrimSpace(getenv(envHousekeeperRepoDir))
	if repoDir == "" {
		repoDir = filepath.Join(home, "repo")
	}
	worktreeRoot = strings.TrimSpace(getenv(envHousekeeperWorktreeRoot))
	if worktreeRoot == "" {
		worktreeRoot = filepath.Join(home, "worktrees")
	}
	sockPath = housekeeper.ResolveInspectSockPath(getenv)
	return repoDir, worktreeRoot, home, user, sockPath
}

func loadOptionalHubRuntimeConfig(repoDir string) housekeeper.HubRuntimeConfig {
	getenv := hkOps.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if credDir := strings.TrimSpace(getenv("CREDENTIALS_DIRECTORY")); credDir != "" {
		credPath := filepath.Join(credDir, housekeeper.HubCredentialFileName)
		if cfg, err := hkOps.loadHubConfig(credPath); err == nil {
			return cfg
		}
	}
	cfg := housekeeper.HubRuntimeConfig{
		GHToken:        strings.TrimSpace(getenv("GH_TOKEN")),
		GitAuthorName:  strings.TrimSpace(getenv("GIT_AUTHOR_NAME")),
		GitAuthorEmail: strings.TrimSpace(getenv("GIT_AUTHOR_EMAIL")),
	}
	_ = repoDir
	return cfg
}

// cappedTailBuffer safely captures the trailing max bytes across concurrent Stdout/Stderr writes.
type cappedTailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newCappedTailBuffer(max int) *cappedTailBuffer {
	return &cappedTailBuffer{max: max}
}

func (b *cappedTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		return len(p), nil
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.max {
		drop := len(b.buf) - b.max
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:b.max]
	}
	return len(p), nil
}

func (b *cappedTailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

type workSession struct {
	title   string
	ompArgs []string
	cleanup func()
}

func prepareWorkSession(ctx context.Context, overlayBaseDir, sockPath string, req housekeeper.WorkRequest, autoMode, localHub, telegramEnabled bool) (workSession, error) {
	var (
		defect          *housekeeper.Defect
		containers      []housekeeper.ContainerStatus
		containersError string
	)

	defectID := strings.TrimSpace(req.DefectID)
	problem := strings.TrimSpace(req.Problem)

	if localHub {
		var psErr error
		containers, psErr = hkOps.fetchLocalContainers(ctx, sockPath)
		if psErr != nil {
			containersError = psErr.Error()
		}
		switch {
		case defectID != "":
			if problem != "" {
				return workSession{}, errors.New("pass either <defect-id> or --problem, not both")
			}
			d, err := hkOps.fetchLocalDefect(ctx, sockPath, defectID)
			if err != nil {
				return workSession{}, err
			}
			defect = &d
		case problem != "":
		default:
			defs, err := hkOps.fetchLocalDefects(ctx, sockPath, false)
			if err != nil {
				return workSession{}, err
			}
			if len(defs) == 0 {
				return workSession{}, errors.New("no open factory defects on Hub; pass --problem \"<description>\" for a live incident")
			}
			d, err := hkOps.fetchLocalDefect(ctx, sockPath, defs[0].ID)
			if err != nil {
				return workSession{}, err
			}
			defect = &d
		}
	} else {
		client, _, sshInitErr := hkOps.loadClient()
		if sshInitErr != nil {
			containersError = sshInitErr.Error()
		} else {
			var psErr error
			containers, psErr = hkOps.fetchHubPs(ctx, client)
			if psErr != nil {
				containersError = psErr.Error()
			}
		}
		switch {
		case defectID != "":
			if problem != "" {
				return workSession{}, errors.New("pass either <defect-id> or --problem, not both")
			}
			if sshInitErr != nil {
				return workSession{}, sshInitErr
			}
			d, err := hkOps.fetchDefect(ctx, client, defectID)
			if err != nil {
				return workSession{}, err
			}
			defect = &d
		case problem != "":
		default:
			if sshInitErr != nil {
				return workSession{}, fmt.Errorf("cannot pick an open defect without Hub SSH (pass --problem instead): %w", sshInitErr)
			}
			defs, err := hkOps.fetchDefects(ctx, client, false)
			if err != nil {
				return workSession{}, err
			}
			if len(defs) == 0 {
				return workSession{}, errors.New("no open factory defects on Hub; pass --problem \"<description>\" for a live incident")
			}
			d, err := hkOps.fetchDefect(ctx, client, defs[0].ID)
			if err != nil {
				return workSession{}, err
			}
			defect = &d
		}
	}

	title := problem
	if defect != nil {
		title = fmt.Sprintf("%s — %s", defect.ID, defect.Title)
	}

	skillText, err := hkOps.readSkillText()
	if err != nil {
		return workSession{}, fmt.Errorf("load embedded aitown-housekeeper skill: %w", err)
	}
	prompt := housekeeper.BuildPrompt(housekeeper.PromptOptions{
		Defect:          defect,
		Problem:         problem,
		Containers:      containers,
		ContainersError: containersError,
		Auto:            autoMode,
		LocalHub:        localHub,
		TelegramEnabled: telegramEnabled && !localHub,
	})

	tmpDir, err := os.MkdirTemp("", "aitown-housekeeper-*")
	if err != nil {
		return workSession{}, err
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	skillPath := filepath.Join(tmpDir, "SKILL.md")
	promptPath := filepath.Join(tmpDir, "task.md")
	if err := os.WriteFile(skillPath, []byte(skillText), 0o600); err != nil {
		cleanup()
		return workSession{}, err
	}
	if err := os.WriteFile(promptPath, []byte(prompt), 0o600); err != nil {
		cleanup()
		return workSession{}, err
	}

	ompArgs := []string{}
	if autoMode {
		ompArgs = append(ompArgs, "-p", "--no-session")
	}
	cfgPath, _, cfgErr := resolveOMPConfigPath(overlayBaseDir, req.OMPConfig)
	if cfgErr != nil {
		cleanup()
		return workSession{}, cfgErr
	}
	if cfgPath != "" {
		ompArgs = append(ompArgs, "--config", cfgPath)
	}
	if m := strings.TrimSpace(req.Model); m != "" {
		ompArgs = append(ompArgs, "--model", m)
	}
	skillPaths, sErr := resolveHousekeeperSkillPaths(overlayBaseDir, tmpDir)
	if sErr != nil {
		cleanup()
		return workSession{}, fmt.Errorf("load housekeeper specialist skills: %w", sErr)
	}
	ompArgs = append(ompArgs, "--no-skills")
	for _, sp := range skillPaths {
		ompArgs = append(ompArgs, "--skill", sp)
	}
	ompArgs = append(ompArgs, "--append-system-prompt", skillPath, "@"+promptPath)

	return workSession{title: title, ompArgs: ompArgs, cleanup: cleanup}, nil
}

// resolveHousekeeperSkillPaths prefers skills/housekeeper/*/SKILL.md from repoBase (so freshly
// merged skills take effect immediately) and falls back to the embedded HousekeeperSkillsFS.
func resolveHousekeeperSkillPaths(repoBase, tmpDir string) ([]string, error) {
	if strings.TrimSpace(repoBase) != "" {
		matches, err := filepath.Glob(filepath.Join(repoBase, "skills", "housekeeper", "*", "SKILL.md"))
		if err == nil && len(matches) > 0 {
			sort.Strings(matches)
			return matches, nil
		}
	}
	var paths []string
	err := fs.WalkDir(skills.HousekeeperSkillsFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Base(p) != "SKILL.md" {
			return nil
		}
		data, rerr := skills.HousekeeperSkillsFS.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		dst := filepath.Join(tmpDir, "skills", filepath.FromSlash(strings.TrimPrefix(p, "housekeeper/")))
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0o700); mkErr != nil {
			return mkErr
		}
		if wErr := os.WriteFile(dst, data, 0o600); wErr != nil {
			return wErr
		}
		paths = append(paths, dst)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	return paths, nil
}

func resolveOMPConfigPath(repoDir, explicit string) (string, string, error) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		if !filepath.IsAbs(trimmed) {
			trimmed = filepath.Join(repoDir, trimmed)
		}
		if st, err := os.Stat(trimmed); err != nil || st.IsDir() {
			return "", "", fmt.Errorf("omp config overlay %q not found", explicit)
		}
		display := explicit
		if rel, rerr := filepath.Rel(repoDir, trimmed); rerr == nil && !strings.HasPrefix(rel, "..") {
			display = filepath.ToSlash(rel)
		}
		return trimmed, display, nil
	}
	defPath := filepath.Join(repoDir, housekeeper.DefaultOMPConfigRelPath)
	if st, err := os.Stat(defPath); err == nil && !st.IsDir() {
		return defPath, housekeeper.DefaultOMPConfigRelPath, nil
	}
	return "", "", nil
}

func housekeeperOpsCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "housekeeper",
		Short: "Operate the Hub-hosted lean Housekeeper (aitown-hk + omp + 24/7 Telegram bot)",
		Long: "Agile outside-in Housekeeper (ADR-0013): runs 24/7 directly on the Hub VPS under the unprivileged " +
			"`aitown-hk` system user (no sudo, no docker group, no age key, systemd LoadCredential, socket-activated " +
			"read-only inspector, fixed-action ops/apply sockets). Access it from any workstation or mobile terminal via " +
			"`shell`, `omp`, `login`, `models`, " +
			"or the Hub Telegram bot — completely decoupled from your workstation.",
	}
	c.AddCommand(
		hkSetupCommand(),
		hkShellCommand(),
		hkOMPCommand(),
		hkInspectCommand(),
		hkOpsCommand(),
		hkLoginCommand(),
		hkModelsCommand(),
		hkStatusCommand(),
		hkDefectsCommand(),
		hkLogsCommand(),
		hkWorkCommand(),
		hkApplyCommand(),
		hkNotifyCommand(),
		hkBotCommand(),
	)
	return c
}

func hkSetupCommand() *cobra.Command {
	var (
		tokenStdin    bool
		ghTokenStdin  bool
		noGHToken     bool
		chatID        string
		allowedUsers  string
		repoURL       string
		waitTimeout   time.Duration
		ageRecipient  string
		noTestMessage bool
		applyHub      bool
		dryRun        bool
	)
	c := &cobra.Command{
		Use:   "setup",
		Short: "Configure and encrypt the Hub-hosted Housekeeper SOPS profile (secrets/hub-housekeeper.sops.yaml)",
		Long: "Validates a dedicated @BotFather token live against Telegram getMe, rejects reusing the Hermes Factory bot token, " +
			"validates an optional GitHub fine-grained PAT (rejecting admin permissions), auto-discovers chat_id and operator user ID " +
			"from a message (unless --chat-id is given), encrypts secrets/hub-housekeeper.sops.yaml in memory using SOPS+age, " +
			"registers slash commands, and with --apply streams Hub secrets and enables aitown-housekeeper-bot.service on the Hub.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			repoDir := resolveRepoDir()

			var (
				token string
				err   error
			)
			if tokenStdin {
				raw, rerr := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 4096))
				if rerr != nil {
					return fmt.Errorf("read bot token from stdin: %w", rerr)
				}
				token = strings.TrimSpace(string(raw))
			} else {
				token, err = hkOps.readTokenPrompt("Housekeeper Telegram BotFather token")
				if err != nil {
					return err
				}
			}
			if err := housekeeper.ValidateBotTokenFormat(token); err != nil {
				return err
			}
			if err := hkOps.checkNotHermes(ctx, repoDir, token); err != nil {
				return err
			}
			ident, err := hkOps.verifyBotToken(ctx, token)
			if err != nil {
				return err
			}
			if !flagJSON && ident.Username != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "Validated Telegram bot: @%s\n", ident.Username)
			}

			rURL := strings.TrimSpace(repoURL)
			if rURL == "" {
				rURL = defaultRepoURL(repoDir)
			}
			if rURL != "" {
				if err := housekeeper.ValidateRepoURL(rURL); err != nil {
					return err
				}
			}

			var ghTok string
			if !noGHToken {
				if ghTokenStdin {
					if tokenStdin {
						return errors.New("cannot combine --token-stdin and --gh-token-stdin")
					}
					raw, rerr := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 4096))
					if rerr != nil {
						return fmt.Errorf("read GitHub token from stdin: %w", rerr)
					}
					ghTok = strings.TrimSpace(string(raw))
				} else if !tokenStdin {
					promptVal, perr := hkOps.readTokenPrompt("Optional PR-only GitHub fine-grained PAT (blank to skip)")
					if perr == nil {
						ghTok = strings.TrimSpace(promptVal)
					}
				}
			}
			if ghTok != "" {
				if err := hkOps.verifyGHToken(ctx, rURL, ghTok); err != nil {
					return err
				}
			}

			cid := strings.TrimSpace(chatID)
			allowedRaw := strings.TrimSpace(allowedUsers)
			if cid == "" {
				if !flagJSON {
					target := "your bot"
					if ident.Username != "" {
						target = "@" + ident.Username
					}
					fmt.Fprintf(cmd.OutOrStdout(), "Send /start (or any message) to %s in Telegram now (waiting up to %s)...\n", target, waitTimeout.Round(time.Second))
				}
				disc, derr := hkOps.discoverChat(ctx, token, waitTimeout)
				if derr != nil {
					return derr
				}
				cid = strconv.FormatInt(disc.ChatID, 10)
				if allowedRaw == "" && disc.UserID > 0 {
					allowedRaw = strconv.FormatInt(disc.UserID, 10)
				}
			}

			allowedMap, err := housekeeper.ResolveAllowedUsers(housekeeper.TelegramCreds{
				ChatID:          cid,
				AllowedUsersRaw: allowedRaw,
			}, nil)
			if err != nil {
				return err
			}
			parsedCID, _ := strconv.ParseInt(cid, 10, 64)
			chatType := "private"
			if parsedCID < 0 {
				chatType = "group"
			}

			rec, err := hkOps.resolveAgeRecip(ageRecipient)
			if err != nil {
				return err
			}

			status := "dry-run"
			testSent := false
			applied := false
			profilePath := housekeeper.HubSecretRelPath

			if !dryRun {
				in := housekeeper.HubSecretInput{
					BotToken:     token,
					ChatID:       cid,
					AllowedUsers: allowedRaw,
					RepoURL:      rURL,
					GHToken:      ghTok,
				}
				savedPath, serr := hkOps.saveHubSecret(ctx, repoDir, rec, in)
				if serr != nil {
					return serr
				}
				if rel, rerr := filepath.Rel(repoDir, savedPath); rerr == nil && rel != "" {
					profilePath = filepath.ToSlash(rel)
				}
				if rerr := hkOps.registerBotCmds(ctx, token); rerr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: failed to register Telegram command menu: %v\n", rerr)
				}
				if !noTestMessage {
					creds := housekeeper.TelegramCreds{
						BotToken:        token,
						ChatID:          cid,
						AllowedUsersRaw: allowedRaw,
						Source:          "hub-housekeeper",
					}
					if terr := hkOps.sendTelegram(ctx, creds, housekeeper.NotifyMessage{
						Event: housekeeper.EventSolution,
						Title: "Housekeeper Hub configurado",
						Body:  "Perfil criptografado em secrets/hub-housekeeper.sops.yaml. Comandos ativos: /status, /defects, /work, /cancel, /notify, /help.",
					}); terr != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "warning: failed to send Telegram confirmation message: %v\n", terr)
					} else {
						testSent = true
					}
				}
				if applyHub {
					client, _, cerr := hkOps.loadClient()
					if cerr != nil {
						return cerr
					}
					if aerr := hkOps.applyHubSecret(ctx, client, repoDir); aerr != nil {
						return aerr
					}
					applied = true
				}
				status = "configured"
			}

			if flagJSON {
				return printJSON(map[string]any{
					"status":              status,
					"bot_username":        ident.Username,
					"profile_path":        profilePath,
					"chat_type":           chatType,
					"allowed_users_count": len(allowedMap),
					"gh_token_configured": ghTok != "",
					"test_message_sent":   testSent,
					"applied_to_hub":      applied,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(),
				"Housekeeper Hub profile %s: profile=%s bot=@%s chat_type=%s allowed_users=%d gh_token=%t test_message=%t applied_to_hub=%t\n",
				status, profilePath, ident.Username, chatType, len(allowedMap), ghTok != "", testSent, applied,
			)
			if !dryRun && !applied {
				fmt.Fprintln(cmd.OutOrStdout(), "Next: ./bin/aitown configure secrets apply --target hub && ./bin/aitown housekeeper login && ./bin/aitown housekeeper shell")
			}
			return nil
		},
	}
	c.Flags().BoolVar(&tokenStdin, "token-stdin", false, "Read the @BotFather token from stdin (non-interactive)")
	c.Flags().BoolVar(&ghTokenStdin, "gh-token-stdin", false, "Read the optional PR-only GitHub PAT from stdin")
	c.Flags().BoolVar(&noGHToken, "no-gh-token", false, "Skip prompting for a GitHub fine-grained PAT")
	c.Flags().StringVar(&chatID, "chat-id", "", "Numeric Telegram chat ID (skips getUpdates auto-discovery)")
	c.Flags().StringVar(&allowedUsers, "allowed-users", "", "Comma-separated positive Telegram operator user IDs (required for group/channel chat_id)")
	c.Flags().StringVar(&repoURL, "repo-url", "", "Credential-free HTTPS repository URL cloned by aitown-hk on the Hub")
	c.Flags().DurationVar(&waitTimeout, "wait", 60*time.Second, "Timeout waiting for a Telegram message during auto-discovery")
	c.Flags().StringVar(&ageRecipient, "age", "", "Age public recipient (defaults to $SOPS_AGE_RECIPIENTS or local age key)")
	c.Flags().BoolVar(&noTestMessage, "no-test-message", false, "Skip sending the confirmation test message to Telegram")
	c.Flags().BoolVar(&applyHub, "apply", false, "Stream Hub secrets via SSH and enable/restart aitown-housekeeper-bot.service on Hub")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "Validate token, GitHub PAT, chat discovery, and age recipient without writing secrets or touching Hub")
	return c
}

func hkShellCommand() *cobra.Command {
	var direct, tui bool
	c := &cobra.Command{
		Use:   "shell",
		Short: "Attach to the Hub-hosted Factory Housekeeper omp session over SSH (persistent hc terminal)",
		Long: "Attaches to the persistent `hc` terminal running `omp` as `aitown-hk` (detach with ctrl+\\). " +
			"Use --direct to run `omp` on the SSH terminal with no multiplexer, or --tui for the full Herdr TUI.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			remote := hubHousekeeperShellCmd
			switch {
			case direct:
				remote += " omp"
			case tui:
				remote += " herdr"
			}
			client, _, err := hkOps.loadClient()
			if err != nil {
				return err
			}
			return hkOps.execInteractiveSSH(cmd.Context(), client, remote)
		},
	}
	c.Flags().BoolVar(&direct, "direct", false, "Run omp directly on the SSH terminal (no multiplexer)")
	c.Flags().BoolVar(&tui, "tui", false, "Start or attach the Herdr TUI session (herdr --session housekeeper)")
	c.MarkFlagsMutuallyExclusive("direct", "tui")
	return c
}

func hkOMPCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "omp [-- args...]",
		Short: "Run omp as aitown-hk directly on the SSH terminal (no multiplexer)",
		Long:  "Runs the Hub-hosted `omp` with the Housekeeper overlay and skills. Pass omp flags after `--`.",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			remote := hubHousekeeperShellCmd + " omp"
			for _, a := range args {
				if strings.ContainsFunc(a, unicode.IsControl) {
					return fmt.Errorf("invalid omp argument %q: control characters are not allowed", a)
				}
				remote += " " + shQuote(a)
			}
			client, _, err := hkOps.loadClient()
			if err != nil {
				return err
			}
			return hkOps.execInteractiveSSH(cmd.Context(), client, remote)
		},
	}
}

// writeHubOutput prints a Hub script response; --json wraps the line-oriented inspector outputs.
func writeHubOutput(cmd *cobra.Command, name, out string) error {
	if flagJSON {
		if raw := strings.TrimSpace(out); json.Valid([]byte(raw)) {
			return printJSON(json.RawMessage(raw))
		}
		return printJSON(map[string]any{"command": name, "output": out})
	}
	fmt.Fprint(cmd.OutOrStdout(), out)
	if out != "" && !strings.HasSuffix(out, "\n") {
		fmt.Fprintln(cmd.OutOrStdout())
	}
	return nil
}

func hkInspectCommand() *cobra.Command {
	var local bool
	c := &cobra.Command{
		Use:   "inspect <cmd> [args...]",
		Short: "Run one read-only Hub/Spoke inspector command",
		Long: "Read-only commands of `aitown-hk-inspect`: ps, health, spoke-health, defects [all], defect <id>, " +
			"logs <container> [lines], boards, cards <board> [all], card <board> <id>, hermes-status, " +
			"spoke-k8s apps|renovate|pods <ns>|events <ns>, spoke-forge repos|pulls [owner/repo], spoke-ci.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := housekeeper.ValidateInspectArgs(args); err != nil {
				return err
			}
			var (
				out string
				err error
			)
			if isLocalHubMode(local) {
				_, _, _, _, sockPath := hubPathsFromEnv()
				out, err = hkOps.fetchLocalInspect(cmd.Context(), sockPath, args)
			} else {
				client, _, cerr := hkOps.loadClient()
				if cerr != nil {
					return cerr
				}
				out, err = hkOps.fetchRemoteInspect(cmd.Context(), client, args)
			}
			if err != nil {
				return err
			}
			return writeHubOutput(cmd, args[0], out)
		},
	}
	c.Flags().BoolVar(&local, "local", false, "Use the Hub local read-only inspector Unix socket")
	return c
}

func hkOpsCommand() *cobra.Command {
	var local bool
	c := &cobra.Command{
		Use:   "ops <cmd> [args...]",
		Short: "Run one fixed-action Factory operation on the Hub",
		Long: "Fixed actions of `aitown-hk-ops`: restart-hermes, restart-service <service>, " +
			"kanban-action <board> <task-id> unblock|archive|approve_gate|promote|reopen|conclude [note], " +
			"kanban-switch <board>, sandbox-prune, toolchains-sync, reprobe-capabilities, " +
			"spoke-prune-failed-pods <forge|ci|ci-build|renovate|products>, " +
			"spoke-rollout-restart <forge|ci|monitoring|products> <deployments|statefulsets> <name>, " +
			"spoke-argocd-refresh <application>, spoke-trigger-renovate, apply-plan, apply. The note is plain text.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req := slices.Clone(args)
			if req[0] == "kanban-action" && len(req) == 5 {
				if len(req[4]) == 0 || len(req[4]) > housekeeper.MaxOpsNoteBytes {
					return fmt.Errorf("note must be 1-%d bytes", housekeeper.MaxOpsNoteBytes)
				}
				req[4] = base64.StdEncoding.EncodeToString([]byte(req[4]))
			}
			if err := housekeeper.ValidateOpsArgs(req); err != nil {
				return err
			}
			var (
				out string
				err error
			)
			if isLocalHubMode(local) {
				out, err = hkOps.fetchLocalOps(cmd.Context(), housekeeper.ResolveOpsSockPath(hkOps.getenv), req)
			} else {
				client, _, cerr := hkOps.loadClient()
				if cerr != nil {
					return cerr
				}
				out, err = hkOps.fetchRemoteOps(cmd.Context(), client, req)
			}
			if err != nil {
				return err
			}
			return writeHubOutput(cmd, req[0], out)
		},
	}
	c.Flags().BoolVar(&local, "local", false, "Use the Hub local fixed-action ops Unix socket")
	return c
}

func hkLoginCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "login [provider]",
		Short: "Authenticate LLM providers inside the isolated aitown-hk omp store on the Hub",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			remote := hubHousekeeperShellCmd + " login"
			if len(args) == 1 {
				prov := strings.TrimSpace(args[0])
				if !safeProviderRE.MatchString(prov) {
					return fmt.Errorf("invalid provider name %q", args[0])
				}
				remote += " " + shQuote(prov)
			}
			client, _, err := hkOps.loadClient()
			if err != nil {
				return err
			}
			return hkOps.execInteractiveSSH(cmd.Context(), client, remote)
		},
	}
}

func hkModelsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "models [args...]",
		Short: "List or search models in the isolated aitown-hk omp store on the Hub",
		RunE: func(cmd *cobra.Command, args []string) error {
			remote := hubHousekeeperShellCmd + " models"
			for _, a := range args {
				if !safeModelArgRE.MatchString(a) {
					return fmt.Errorf("invalid models argument %q", a)
				}
				remote += " " + shQuote(a)
			}
			client, _, err := hkOps.loadClient()
			if err != nil {
				return err
			}
			return hkOps.streamSSH(cmd.Context(), client, cmd.OutOrStdout(), cmd.ErrOrStderr(), remote)
		},
	}
}

func hkLogsCommand() *cobra.Command {
	var (
		tail  int
		local bool
	)
	c := &cobra.Command{
		Use:   "logs <container>",
		Short: "Read redacted trailing logs for one managed aitown-* Hub container",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			if err := housekeeper.ValidateContainerName(name); err != nil {
				return err
			}
			lines, err := housekeeper.ValidateLogLines(tail)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			var logs string
			if isLocalHubMode(local) {
				_, _, _, _, sockPath := hubPathsFromEnv()
				logs, err = hkOps.fetchLocalLogs(ctx, sockPath, name, lines)
			} else {
				client, _, cerr := hkOps.loadClient()
				if cerr != nil {
					return cerr
				}
				logs, err = hkOps.fetchHubLogs(ctx, client, name, lines)
			}
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(map[string]any{"container": name, "tail": lines, "logs": logs})
			}
			fmt.Fprint(cmd.OutOrStdout(), logs)
			if logs != "" && !strings.HasSuffix(logs, "\n") {
				fmt.Fprintln(cmd.OutOrStdout())
			}
			return nil
		},
	}
	c.Flags().IntVar(&tail, "tail", 80, "Number of trailing log lines (1-200)")
	c.Flags().BoolVar(&local, "local", false, "Read logs via the Hub local read-only inspector Unix socket")
	return c
}

func hkStatusCommand() *cobra.Command {
	var (
		target string
		strict bool
		local  bool
	)
	c := &cobra.Command{
		Use:   "status",
		Short: "Check Hub/Spoke readiness probes and Hub container states (works even when Hermes is down)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			t := strings.ToLower(strings.TrimSpace(target))
			if t == "" {
				t = "all"
			}
			if t != "all" && t != "hub" && t != "spoke" {
				return fmt.Errorf("invalid --target %q (allowed: hub, spoke, all)", target)
			}
			ctx := cmd.Context()
			var (
				rep        readiness.Report
				containers []housekeeper.ContainerStatus
				unhealthy  []housekeeper.ContainerStatus
				psErr      error
			)
			if isLocalHubMode(local) {
				_, _, _, _, sockPath := hubPathsFromEnv()
				var serr error
				rep, serr = hkOps.fetchLocalStatus(ctx, sockPath, t)
				if serr != nil {
					return serr
				}
				if t == "all" || t == "hub" {
					containers, psErr = hkOps.fetchLocalContainers(ctx, sockPath)
				}
			} else {
				client, _, err := hkOps.loadClient()
				if err != nil {
					return err
				}
				rep = hkOps.runDoctor(ctx, client, t)
				if t == "all" || t == "hub" {
					containers, psErr = hkOps.fetchHubPs(ctx, client)
				}
			}
			for _, ct := range containers {
				if ct.State != "running" {
					unhealthy = append(unhealthy, ct)
				}
			}

			if flagJSON {
				if err := printJSON(map[string]any{
					"healthy":              rep.Healthy,
					"report":               rep,
					"hub_containers":       containers,
					"non_running_hub":      unhealthy,
					"containers_check_err": errString(psErr),
				}); err != nil {
					return err
				}
			} else {
				fmt.Fprint(cmd.OutOrStdout(), readiness.FormatTable(rep))
				if psErr != nil {
					fmt.Fprintf(cmd.OutOrStdout(), "\nWarning: failed to inspect Hub containers: %v\n", psErr)
				} else if len(unhealthy) > 0 {
					w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
					fmt.Fprintln(w, "\nHUB CONTAINERS NOT RUNNING:")
					for _, ct := range unhealthy {
						fmt.Fprintf(w, "  %s\t%s\t%s\n", ct.Name, ct.State, ct.Status)
					}
					_ = w.Flush()
				}
			}
			if strict && !rep.Healthy {
				return errors.New("housekeeper status: one or more critical probes failed")
			}
			return nil
		},
	}
	c.Flags().StringVar(&target, "target", "all", "Target: hub | spoke | all")
	c.Flags().BoolVar(&strict, "strict", false, "Exit non-zero when a critical probe is degraded")
	c.Flags().BoolVar(&local, "local", false, "Read status via the Hub local read-only inspector Unix socket")
	return c
}

func hkDefectsCommand() *cobra.Command {
	var (
		includeAll bool
		local      bool
	)
	c := &cobra.Command{
		Use:   "defects",
		Short: "List factory defect cards straight from the Hub Kanban DB plus Hub container health",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			var (
				defs       []housekeeper.Defect
				containers []housekeeper.ContainerStatus
				err        error
				psErr      error
			)
			if isLocalHubMode(local) {
				_, _, _, _, sockPath := hubPathsFromEnv()
				defs, err = hkOps.fetchLocalDefects(ctx, sockPath, includeAll)
				if err != nil {
					return err
				}
				containers, psErr = hkOps.fetchLocalContainers(ctx, sockPath)
			} else {
				client, _, cerr := hkOps.loadClient()
				if cerr != nil {
					return cerr
				}
				defs, err = hkOps.fetchDefects(ctx, client, includeAll)
				if err != nil {
					return err
				}
				containers, psErr = hkOps.fetchHubPs(ctx, client)
			}
			var unhealthy []housekeeper.ContainerStatus
			for _, ct := range containers {
				if ct.State != "running" {
					unhealthy = append(unhealthy, ct)
				}
			}

			if flagJSON {
				return printJSON(map[string]any{
					"defects":              defs,
					"hub_containers":       containers,
					"non_running_hub":      unhealthy,
					"containers_check_err": errString(psErr),
				})
			}

			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			if len(unhealthy) > 0 {
				fmt.Fprintln(w, "HUB CONTAINERS NOT RUNNING:")
				for _, ct := range unhealthy {
					fmt.Fprintf(w, "  %s\t%s\t%s\n", ct.Name, ct.State, ct.Status)
				}
				fmt.Fprintln(w)
			}
			if len(defs) == 0 {
				fmt.Fprintln(w, "No factory defect cards found.")
				return w.Flush()
			}
			fmt.Fprintln(w, "ID\tPRI\tSTATUS\tTITLE")
			for _, d := range defs {
				fmt.Fprintf(w, "%s\tP%d\t%s\t%s\n", d.ID, d.Priority, d.Status, d.Title)
			}
			fmt.Fprintln(w, "\nRun: aitown housekeeper work <defect-id>")
			return w.Flush()
		},
	}
	c.Flags().BoolVar(&includeAll, "all", false, "Include done and archived defect cards")
	c.Flags().BoolVar(&local, "local", false, "Read defects via the Hub local read-only inspector Unix socket")
	return c
}

func hkWorkCommand() *cobra.Command {
	var (
		problem    string
		model      string
		ompConfig  string
		autoMode   bool
		local      bool
		noTelegram bool
	)
	c := &cobra.Command{
		Use:   "work [defect-id]",
		Short: "Diagnose and fix a factory defect or Hub incident using the Hub-hosted aitown-hk omp",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			req := housekeeper.WorkRequest{Problem: problem, Model: model, OMPConfig: ompConfig}
			if len(args) == 1 {
				req.DefectID = args[0]
			}

			if !isLocalHubMode(local) {
				// Delegate to the Hub over SSH so omp never runs on the operator workstation.
				remote := hubHousekeeperShellCmd + " work"
				if req.DefectID != "" {
					if err := housekeeper.ValidateDefectID(req.DefectID); err != nil {
						return err
					}
					remote += " " + shQuote(req.DefectID)
				}
				if strings.TrimSpace(req.Problem) != "" {
					remote += " --problem " + shQuote(strings.TrimSpace(req.Problem))
				}
				if strings.TrimSpace(req.Model) != "" {
					if !safeModelArgRE.MatchString(strings.TrimSpace(req.Model)) {
						return fmt.Errorf("invalid --model value %q", req.Model)
					}
					remote += " --model " + shQuote(strings.TrimSpace(req.Model))
				}
				if strings.TrimSpace(req.OMPConfig) != "" {
					remote += " --omp-config " + shQuote(strings.TrimSpace(req.OMPConfig))
				}
				if autoMode {
					remote += " --auto"
				}
				client, _, err := hkOps.loadClient()
				if err != nil {
					return err
				}
				return hkOps.execInteractiveSSH(ctx, client, remote)
			}

			// Hub local execution under `aitown-hk` with scrubbed env and ephemeral git worktree.
			ompBin, err := hkOps.lookPath("omp")
			if err != nil {
				return errors.New("omp not found on PATH on Hub")
			}
			repoDir, worktreeRoot, home, user, sockPath := hubPathsFromEnv()
			hubCfg := loadOptionalHubRuntimeConfig(repoDir)
			childEnv := buildOMPChildEnv(hubCfg, home, user, "/usr/local/bin:/usr/bin:/bin", sockPath)

			workDir, cleanupWT, wtErr := hkOps.prepareWorktree(ctx, repoDir, worktreeRoot, hubCfg.RepoURL, childEnv)
			if wtErr != nil {
				return wtErr
			}
			defer cleanupWT()

			overlayBase := workDir
			if _, serr := os.Stat(filepath.Join(workDir, housekeeper.DefaultOMPConfigRelPath)); serr != nil {
				overlayBase = repoDir
			}
			sess, err := prepareWorkSession(ctx, overlayBase, sockPath, req, autoMode, true, false)
			if err != nil {
				return err
			}
			defer sess.cleanup()

			if err := hkOps.runOMP(ctx, workDir, ompBin, sess.ompArgs, childEnv); err != nil {
				if !noTelegram && hubCfg.Creds.BotToken != "" {
					_ = hkOps.sendTelegram(ctx, hubCfg.Creds, housekeeper.NotifyMessage{
						Event: housekeeper.EventProblem,
						Title: sess.title,
						Body:  fmt.Sprintf("Sessão omp no Hub encerrou com erro: %v", err),
					})
				}
				return err
			}
			return nil
		},
	}
	c.Flags().StringVar(&problem, "problem", "", "Describe a live incident or problem (works even when Hermes is down)")
	c.Flags().StringVar(&model, "model", "", "Optional omp model override (provider/model)")
	c.Flags().StringVar(&ompConfig, "omp-config", "", "Optional omp config overlay path (defaults to factory/config/housekeeper-omp.yaml when present)")
	c.Flags().BoolVar(&autoMode, "auto", false, "Run omp non-interactively (-p --no-session); forbids live VPS mutations")
	c.Flags().BoolVar(&local, "local", false, "Execute omp locally as aitown-hk on the Hub (uses Unix inspector socket + ephemeral worktree)")
	c.Flags().BoolVar(&noTelegram, "no-telegram", false, "Disable Telegram notifications for this run")
	return c
}

func hkApplyCommand() *cobra.Command {
	var (
		dryRun bool
		plan   bool
		local  bool
	)
	c := &cobra.Command{
		Use:   "apply",
		Short: "Apply merged origin/main changes on the Hub (Tiers 0/A/B/C; Tier D operator only; Tier E blocked)",
		Long: "Invokes the root-owned fixed-action applier (`aitown-hk-apply`) on the Hub. It fetches `origin/main` into " +
			"an isolated root-owned clone, classifies the diff and verifies Hub health. Tiers 0/A/B/C apply from anywhere. " +
			"Tier D (Hub images, Compose/lockfiles, Spoke GitOps) applies when an operator runs this command from the " +
			"workstation (sudo over SSH) or approves it in the dedicated approver bot (requested from the " +
			"Telegram bot); plain socket applies answer approval_required. Tier E " +
			"(secrets, auth, ACL, routes, host OS/firewall, unknown paths) is always blocked. waiting_ci means CI has " +
			"not published the signed Hub images yet; nothing was modified.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			preview := dryRun || plan
			action := "apply"
			if preview {
				action = "plan"
			}
			var (
				res housekeeper.ApplyPlan
				err error
			)
			if isLocalHubMode(local) {
				sockPath := housekeeper.ResolveApplySockPath(hkOps.getenv)
				res, err = hkOps.fetchLocalApply(ctx, sockPath, action)
			} else {
				client, _, cerr := hkOps.loadClient()
				if cerr != nil {
					return cerr
				}
				res, err = hkOps.fetchRemoteApply(ctx, client, !preview)
			}
			if err != nil {
				return err
			}
			if flagJSON {
				if jerr := printJSON(res); jerr != nil {
					return jerr
				}
			} else {
				fmt.Fprint(cmd.OutOrStdout(), housekeeper.FormatApplyReportText(res))
			}
			if !preview && slices.Contains([]string{"blocked", "cooldown", "waiting_ci", "approval_required", "approval_expired", "denied"}, res.Status) {
				return fmt.Errorf("housekeeper apply %s: %s", res.Status, res.Detail)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&dryRun, "dry-run", false, "Plan and classify changes from origin/main without mutating the Hub")
	c.Flags().BoolVar(&plan, "plan", false, "Alias of --dry-run (preview planned rollout tiers)")
	c.Flags().BoolVar(&local, "local", false, "Call the Hub local fixed-action apply Unix socket")
	return c
}

func hkNotifyCommand() *cobra.Command {
	var (
		eventRaw string
		title    string
		body     string
		prURL    string
		dryRun   bool
	)
	c := &cobra.Command{
		Use:   "notify",
		Short: "Send a redacted Housekeeper notification to Telegram (start, problem, solution, pr)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ev, err := housekeeper.ParseEvent(eventRaw)
			if err != nil {
				return err
			}
			if strings.TrimSpace(title) == "" {
				return errors.New("--title is required")
			}
			repoDir := resolveRepoDir()
			msg := housekeeper.NotifyMessage{
				Event: ev,
				Title: title,
				Body:  body,
				PRURL: prURL,
			}
			creds, err := hkOps.resolveCreds(cmd.Context(), repoDir)
			if err != nil {
				return err
			}
			rendered := housekeeper.FormatTelegramHTML(msg)
			if dryRun {
				if flagJSON {
					return printJSON(map[string]any{
						"status":  "dry-run",
						"source":  creds.Source,
						"event":   ev,
						"message": rendered,
					})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "[dry-run] source=%s event=%s\n%s\n", creds.Source, ev, rendered)
				return nil
			}
			if err := hkOps.sendTelegram(cmd.Context(), creds, msg); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(map[string]any{"status": "sent", "source": creds.Source, "event": ev})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Sent Housekeeper notification (%s) via %s.\n", ev, creds.Source)
			return nil
		},
	}
	c.Flags().StringVar(&eventRaw, "event", "", "Notification type: start | problem | solution | pr (required)")
	c.Flags().StringVar(&title, "title", "", "Short notification title (required)")
	c.Flags().StringVar(&body, "body", "", "Notification body (automatically redacted before sending)")
	c.Flags().StringVar(&prURL, "pr", "", "Pull Request URL (adds review-required reminder)")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "Validate credentials and print rendered HTML without sending")
	return c
}

const (
	envHousekeeperWatchInterval = "AITOWN_HOUSEKEEPER_WATCH_INTERVAL"
	envHousekeeperAutoWork      = "AITOWN_HOUSEKEEPER_AUTO_WORK"
	envHousekeeperAutoApply     = "AITOWN_HOUSEKEEPER_AUTO_APPLY"
	defaultHubWatchInterval     = 2 * time.Minute
)

func hkBotCommand() *cobra.Command {
	var (
		model       string
		ompConfig   string
		pollTimeout time.Duration
		workTimeout time.Duration
		local       bool
		dryRun      bool

		watchInterval time.Duration
		autoWork      bool
		autoApplyFlag bool
	)
	c := &cobra.Command{
		Use:   "bot",
		Short: "Run the 24/7 Hub-hosted Housekeeper Telegram long-polling bot (aitown-hk + LoadCredential)",
		Long: "Runs directly on the Hub VPS under the unprivileged aitown-hk user (aitown-housekeeper-bot.service). " +
			"Refuses to start polling outside --local/Hub mode unless --dry-run is passed, preventing accidental workstation coupling.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			repoDir := resolveRepoDir()
			localMode := isLocalHubMode(local)
			if !dryRun && !localMode {
				return errors.New("refusing to poll Telegram on the workstation; deploy the bot on the Hub (`aitown housekeeper setup --apply`) or pass --local on the Hub host")
			}

			envValue := func(key string) string {
				if hkOps.getenv == nil {
					return ""
				}
				return strings.TrimSpace(hkOps.getenv(key))
			}
			// Flag variables outlive one execution, so resolve into locals.
			watch, auto := watchInterval, autoWork
			if !cmd.Flags().Changed("watch-interval") && localMode {
				watch = defaultHubWatchInterval
				if v := envValue(envHousekeeperWatchInterval); v != "" {
					d, perr := time.ParseDuration(v)
					if perr != nil {
						return fmt.Errorf("invalid %s %q: %w", envHousekeeperWatchInterval, v, perr)
					}
					watch = d
				}
			}
			if watch < 0 {
				return errors.New("defect watch interval must not be negative (0 disables)")
			}
			if !cmd.Flags().Changed("auto-work") {
				v := envValue(envHousekeeperAutoWork)
				auto = v == "1" || strings.EqualFold(v, "true")
			}
			autoApply := autoApplyFlag
			if !cmd.Flags().Changed("auto-apply") {
				switch v := envValue(envHousekeeperAutoApply); strings.ToLower(v) {
				case "":
					autoApply = localMode
				case "1", "true":
					autoApply = true
				case "0", "false":
					autoApply = false
				default:
					return fmt.Errorf("invalid %s %q (use 1, true, 0 or false)", envHousekeeperAutoApply, v)
				}
			}

			var (
				hubCfg housekeeper.HubRuntimeConfig
				creds  housekeeper.TelegramCreds
				err    error
			)
			if getenv := hkOps.getenv; getenv != nil {
				if credDir := strings.TrimSpace(getenv("CREDENTIALS_DIRECTORY")); credDir != "" {
					credPath := filepath.Join(credDir, housekeeper.HubCredentialFileName)
					hubCfg, err = hkOps.loadHubConfig(credPath)
					if err != nil {
						return err
					}
					creds = hubCfg.Creds
				}
			}
			if creds.BotToken == "" {
				creds, err = hkOps.resolveCreds(ctx, repoDir)
				if err != nil {
					return err
				}
				hubCfg.Creds = creds
			}
			allowedUsers, err := hkOps.resolveAllowedUsers(creds)
			if err != nil {
				return err
			}

			hkRepoDir, worktreeRoot, home, user, sockPath := hubPathsFromEnv()
			applySockPath := housekeeper.ResolveApplySockPath(hkOps.getenv)
			overlayBase := repoDir
			if localMode {
				if _, serr := os.Stat(filepath.Join(hkRepoDir, housekeeper.DefaultOMPConfigRelPath)); serr == nil {
					overlayBase = hkRepoDir
				}
			}
			_, ompConfigDisplay, cfgErr := resolveOMPConfigPath(overlayBase, ompConfig)
			if cfgErr != nil {
				return cfgErr
			}
			ompBin, ompErr := hkOps.lookPath("omp")
			commands := housekeeper.BotMenuCommands()

			if dryRun {
				names := make([]string, 0, len(commands))
				for _, mc := range commands {
					names = append(names, "/"+mc.Command)
				}
				if flagJSON {
					payload := map[string]any{
						"status":              "dry-run",
						"source":              creds.Source,
						"local_mode":          localMode,
						"allowed_users_count": len(allowedUsers),
						"omp_available":       ompErr == nil,
						"commands":            commands,
						"watch_interval":      watch.String(),
						"auto_work":           auto,
						"auto_apply":          autoApply,
					}
					if ompErr == nil {
						payload["omp_path"] = ompBin
					}
					if ompConfigDisplay != "" {
						payload["omp_config"] = ompConfigDisplay
					}
					return printJSON(payload)
				}
				fmt.Fprintf(cmd.OutOrStdout(),
					"[dry-run] source=%s local=%t allowed_users=%d omp_available=%t omp_path=%s omp_config=%s\ncommands: %s\n",
					creds.Source, localMode, len(allowedUsers), ompErr == nil, ompBin, ompConfigDisplay, strings.Join(names, ", "),
				)
				return nil
			}
			if ompErr != nil {
				return errors.New("omp not found on PATH; install oh-my-pi on the Hub via hub_ops Ansible role")
			}

			var autoWorkStatePath string
			if localMode && home != "" {
				autoWorkStatePath = filepath.Join(home, "autowork.json")
			}

			bot, err := housekeeper.NewBot(housekeeper.BotConfig{
				Creds:        creds,
				AllowedUsers: allowedUsers,
				PollTimeout:  pollTimeout,
				WorkTimeout:  workTimeout,
				DefaultModel: model,

				WatchInterval:     watch,
				AutoWork:          auto,
				AutoApply:         autoApply,
				AutoWorkStatePath: autoWorkStatePath,
				Logf: func(format string, args ...any) {
					fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)
				},
				Handlers: housekeeper.BotHandlers{
					Status: func(sctx context.Context, target string) (housekeeper.StatusSnapshot, error) {
						rep, serr := hkOps.fetchLocalStatus(sctx, sockPath, target)
						if serr != nil {
							return housekeeper.StatusSnapshot{}, serr
						}
						snap := housekeeper.StatusSnapshot{Report: rep}
						if target == "all" || target == "hub" {
							cts, psErr := hkOps.fetchLocalContainers(sctx, sockPath)
							snap.Containers = cts
							snap.ContainersErr = errString(psErr)
						}
						return snap, nil
					},
					Defects: func(dctx context.Context, includeAll bool) ([]housekeeper.Defect, []housekeeper.ContainerStatus, error) {
						defs, derr := hkOps.fetchLocalDefects(dctx, sockPath, includeAll)
						if derr != nil {
							return nil, nil, derr
						}
						cts, _ := hkOps.fetchLocalContainers(dctx, sockPath)
						return defs, cts, nil
					},
					StartWork: func(wctx context.Context, req housekeeper.WorkRequest) (housekeeper.WorkOutcome, error) {
						if strings.TrimSpace(req.OMPConfig) == "" {
							req.OMPConfig = ompConfig
						}
						childEnv := buildOMPChildEnv(hubCfg, home, user, "/usr/local/bin:/usr/bin:/bin", sockPath)
						workDir, cleanupWT, wtErr := hkOps.prepareWorktree(wctx, hkRepoDir, worktreeRoot, hubCfg.RepoURL, childEnv)
						if wtErr != nil {
							return housekeeper.WorkOutcome{}, wtErr
						}
						defer cleanupWT()

						wtOverlayBase := workDir
						if _, serr := os.Stat(filepath.Join(workDir, housekeeper.DefaultOMPConfigRelPath)); serr != nil {
							wtOverlayBase = hkRepoDir
						}
						sess, serr := prepareWorkSession(wctx, wtOverlayBase, sockPath, req, true, true, false)
						if serr != nil {
							return housekeeper.WorkOutcome{}, serr
						}
						defer sess.cleanup()

						out, rerr := hkOps.runOMPCapture(wctx, workDir, ompBin, sess.ompArgs, childEnv)
						return housekeeper.WorkOutcome{Title: sess.title, OutputSummary: out}, rerr
					},
					ApplyPlan: func(actx context.Context) (housekeeper.ApplyPlan, error) {
						return hkOps.fetchLocalApply(actx, applySockPath, "plan")
					},
					ApplyExec: func(actx context.Context, expectedShort string) (housekeeper.ApplyPlan, error) {
						return botApplyExec(actx, applySockPath, expectedShort)
					},
					ApplyWithApproval: func(actx context.Context, expectedShort string) (housekeeper.ApplyPlan, error) {
						return botApplyWithApproval(actx, applySockPath, expectedShort)
					},
				},
			})
			if err != nil {
				return err
			}

			runCtx, cancel := signalContext()
			defer cancel()
			fmt.Fprintf(cmd.ErrOrStderr(),
				"Housekeeper bot listening (source=%s, local=%t, allowed_users=%d, omp=%s, omp_config=%s, poll=%s, work_timeout=%s). Press Ctrl+C to stop.\n",
				creds.Source, localMode, len(allowedUsers), ompBin, ompConfigDisplay, pollTimeout, workTimeout,
			)
			return hkOps.runBot(runCtx, bot)
		},
	}
	c.Flags().StringVar(&model, "model", "", "Default omp model override for /work (provider/model)")
	c.Flags().StringVar(&ompConfig, "omp-config", "", "Optional omp config overlay path (defaults to factory/config/housekeeper-omp.yaml when present)")
	c.Flags().DurationVar(&pollTimeout, "poll-timeout", 30*time.Second, "Telegram getUpdates long-poll timeout (1s-50s)")
	c.Flags().DurationVar(&workTimeout, "work-timeout", 30*time.Minute, "Maximum runtime for a single /work omp execution")
	c.Flags().BoolVar(&local, "local", false, "Run on the Hub host using LoadCredential and the read-only inspector Unix socket")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "Validate credentials, allowlist, omp availability, and commands without polling")
	c.Flags().DurationVar(&watchInterval, "watch-interval", 0, "Defect watch interval (0 disables; with --local defaults to "+envHousekeeperWatchInterval+" or 2m)")
	c.Flags().BoolVar(&autoWork, "auto-work", false, "Initial /autowork state without a saved one (default from "+envHousekeeperAutoWork+")")
	c.Flags().BoolVar(&autoApplyFlag, "auto-apply", false, "Initial /autoapply state without a saved one (with --local defaults to true unless --auto-apply=false or "+envHousekeeperAutoApply+"=0|false)")
	return c
}

// botApplyExec re-plans before applying: origin/main must still be the commit the operator confirmed, and a
// Tier D change is reported without calling apply (the socket would refuse it anyway).
func botApplyExec(ctx context.Context, sockPath, expectedShort string) (housekeeper.ApplyPlan, error) {
	plan, err := hkOps.fetchLocalApply(ctx, sockPath, "plan")
	if err != nil {
		return plan, err
	}
	if expectedShort != "" && !strings.HasPrefix(plan.TargetRevision, expectedShort) {
		return plan, fmt.Errorf("origin/main changed since the confirmation (%s); run /apply again", expectedShort)
	}
	if plan.RequiresOperatorApproval && plan.Status == "planned" {
		plan.Status = "approval_required"
		return plan, nil
	}
	return hkOps.fetchLocalApply(ctx, sockPath, "apply")
}

// applyWithApproval is a test seam.
var applyWithApproval = housekeeper.ApplyWithApproval

// botApplyWithApproval re-plans so root is only asked about the commit the operator saw.
func botApplyWithApproval(ctx context.Context, sockPath, expectedShort string) (housekeeper.ApplyPlan, error) {
	plan, err := hkOps.fetchLocalApply(ctx, sockPath, "plan")
	if err != nil {
		return plan, err
	}
	if expectedShort == "" || !strings.HasPrefix(plan.TargetRevision, expectedShort) {
		return plan, fmt.Errorf("origin/main changed since the plan (%s); run /apply again", expectedShort)
	}
	if plan.Status != "planned" || !plan.RequiresOperatorApproval {
		return plan, nil
	}
	return applyWithApproval(ctx, sockPath, plan.TargetRevision)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
