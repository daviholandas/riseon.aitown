package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/daviholandas/riseon.aitown/internal/housekeeper"
	"github.com/daviholandas/riseon.aitown/internal/readiness"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
	"github.com/daviholandas/riseon.aitown/skills"
)

const ompCaptureTailBytes = 32 * 1024

// hkOpsDeps holds testable seams for the lean Orca + omp Housekeeper CLI commands.
type hkOpsDeps struct {
	loadClient          func() (*sshx.Client, string, error)
	runDoctor           func(ctx context.Context, client *sshx.Client, target string) readiness.Report
	fetchDefects        func(ctx context.Context, client *sshx.Client, includeClosed bool) ([]housekeeper.Defect, error)
	fetchDefect         func(ctx context.Context, client *sshx.Client, id string) (housekeeper.Defect, error)
	fetchHubPs          func(ctx context.Context, client *sshx.Client) ([]housekeeper.ContainerStatus, error)
	resolveCreds        func(ctx context.Context, repoDir string) (housekeeper.TelegramCreds, error)
	resolveAllowedUsers func(creds housekeeper.TelegramCreds) (map[int64]struct{}, error)
	sendTelegram        func(ctx context.Context, creds housekeeper.TelegramCreds, msg housekeeper.NotifyMessage) error
	lookPath            func(name string) (string, error)
	runOMP              func(ctx context.Context, dir, bin string, args []string) error
	runOMPCapture       func(ctx context.Context, dir, bin string, args []string) (string, error)
	runBot              func(ctx context.Context, bot *housekeeper.Bot) error
	readSkillText       func() (string, error)
}

var hkOps = defaultHkOpsDeps()

func defaultHkOpsDeps() hkOpsDeps {
	return hkOpsDeps{
		loadClient: func() (*sshx.Client, string, error) {
			client, _, err := loadClient()
			return client, "", err
		},
		runDoctor:    readiness.Doctor,
		fetchDefects: housekeeper.FetchDefects,
		fetchDefect:  housekeeper.FetchDefect,
		fetchHubPs:   housekeeper.FetchHubContainers,
		resolveCreds: func(ctx context.Context, repoDir string) (housekeeper.TelegramCreds, error) {
			return housekeeper.ResolveTelegramCreds(ctx, repoDir, nil, os.Getenv)
		},
		resolveAllowedUsers: func(creds housekeeper.TelegramCreds) (map[int64]struct{}, error) {
			return housekeeper.ResolveAllowedUsers(creds, os.Getenv)
		},
		sendTelegram: func(ctx context.Context, creds housekeeper.TelegramCreds, msg housekeeper.NotifyMessage) error {
			return housekeeper.SendTelegram(ctx, nil, housekeeper.DefaultTelegramAPIBase, creds, msg)
		},
		lookPath: exec.LookPath,
		runOMP: func(_ context.Context, dir, bin string, args []string) error {
			cmd := exec.Command(bin, args...)
			cmd.Dir = dir
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			signal.Ignore(os.Interrupt)
			defer signal.Reset(os.Interrupt)
			return cmd.Run()
		},
		runOMPCapture: func(ctx context.Context, dir, bin string, args []string) (string, error) {
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Dir = dir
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
	}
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

func prepareWorkSession(ctx context.Context, repoDir string, req housekeeper.WorkRequest, autoMode, telegramEnabled bool) (workSession, error) {
	client, _, sshInitErr := hkOps.loadClient()
	var (
		defect          *housekeeper.Defect
		containers      []housekeeper.ContainerStatus
		containersError string
	)
	if sshInitErr != nil {
		containersError = sshInitErr.Error()
	} else {
		var psErr error
		containers, psErr = hkOps.fetchHubPs(ctx, client)
		if psErr != nil {
			containersError = psErr.Error()
		}
	}

	defectID := strings.TrimSpace(req.DefectID)
	problem := strings.TrimSpace(req.Problem)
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
		// Incident mode works even when Hub SSH or Hermes is down.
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
		TelegramEnabled: telegramEnabled,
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
	if m := strings.TrimSpace(req.Model); m != "" {
		ompArgs = append(ompArgs, "--model", m)
	}
	ompArgs = append(ompArgs, "--append-system-prompt", skillPath, "@"+promptPath)

	_ = repoDir
	return workSession{title: title, ompArgs: ompArgs, cleanup: cleanup}, nil
}

func housekeeperOpsCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "housekeeper",
		Short: "Work factory defects and Hub incidents via Orca + omp with Telegram bot and notifications (zero Hub containers)",
		Long: "Agile outside-in Housekeeper (ADR-0013): reads Hub/Spoke readiness, factory defect cards, and container status " +
			"directly over SSH (works even when aitown-hermes is down), launches omp locally in your Orca terminal, exposes " +
			"1:1 commands via a workstation Telegram long-polling bot, and opens PRs without ever approving or merging.",
	}
	c.AddCommand(hkStatusCommand(), hkDefectsCommand(), hkWorkCommand(), hkNotifyCommand(), hkBotCommand())
	return c
}

func hkStatusCommand() *cobra.Command {
	var (
		target string
		strict bool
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
			client, _, err := hkOps.loadClient()
			if err != nil {
				return err
			}
			rep := hkOps.runDoctor(ctx, client, t)
			var (
				containers []housekeeper.ContainerStatus
				unhealthy  []housekeeper.ContainerStatus
				psErr      error
			)
			if t == "all" || t == "hub" {
				containers, psErr = hkOps.fetchHubPs(ctx, client)
				for _, ct := range containers {
					if ct.State != "running" {
						unhealthy = append(unhealthy, ct)
					}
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
	return c
}

func hkDefectsCommand() *cobra.Command {
	var includeAll bool
	c := &cobra.Command{
		Use:   "defects",
		Short: "List factory defect cards straight from the Hub Kanban DB plus Hub container health",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, _, err := hkOps.loadClient()
			if err != nil {
				return err
			}
			defs, err := hkOps.fetchDefects(ctx, client, includeAll)
			if err != nil {
				return err
			}
			containers, psErr := hkOps.fetchHubPs(ctx, client)
			var unhealthy []housekeeper.ContainerStatus
			for _, ct := range containers {
				if ct.State != "running" {
					unhealthy = append(unhealthy, ct)
				}
			}

			if flagJSON {
				payload := map[string]any{
					"defects":              defs,
					"hub_containers":       containers,
					"non_running_hub":      unhealthy,
					"containers_check_err": errString(psErr),
				}
				return printJSON(payload)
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
	return c
}

func hkWorkCommand() *cobra.Command {
	var (
		problem    string
		model      string
		autoMode   bool
		noTelegram bool
	)
	c := &cobra.Command{
		Use:   "work [defect-id]",
		Short: "Launch omp in this terminal to diagnose and fix a factory defect or Hub incident",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			repoDir := resolveRepoDir()
			ompBin, err := hkOps.lookPath("omp")
			if err != nil {
				return errors.New("omp not found on PATH; install oh-my-pi before running `aitown housekeeper work`")
			}

			req := housekeeper.WorkRequest{Problem: problem, Model: model}
			if len(args) == 1 {
				req.DefectID = args[0]
			}
			sess, err := prepareWorkSession(ctx, repoDir, req, autoMode, !noTelegram)
			if err != nil {
				return err
			}
			defer sess.cleanup()

			notifyBestEffort := func(msg housekeeper.NotifyMessage) {
				if noTelegram {
					return
				}
				creds, cerr := hkOps.resolveCreds(ctx, repoDir)
				if cerr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: Telegram notification skipped: %v\n", cerr)
					return
				}
				if serr := hkOps.sendTelegram(ctx, creds, msg); serr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: Telegram notification failed: %v\n", serr)
				}
			}

			startBody := "Modo interativo (Orca)"
			if autoMode {
				startBody = "Modo automático (--auto, sem mutação ao vivo)"
			}
			notifyBestEffort(housekeeper.NotifyMessage{
				Event: housekeeper.EventStart,
				Title: sess.title,
				Body:  startBody,
			})
			if err := hkOps.runOMP(ctx, repoDir, ompBin, sess.ompArgs); err != nil {
				notifyBestEffort(housekeeper.NotifyMessage{
					Event: housekeeper.EventProblem,
					Title: sess.title,
					Body:  fmt.Sprintf("Sessão omp encerrou com erro: %v", err),
				})
				return err
			}
			return nil
		},
	}
	c.Flags().StringVar(&problem, "problem", "", "Describe a live incident or problem (works even when Hermes is down)")
	c.Flags().StringVar(&model, "model", "", "Optional omp model override (provider/model)")
	c.Flags().BoolVar(&autoMode, "auto", false, "Run omp non-interactively (-p --no-session); forbids live VPS mutations")
	c.Flags().BoolVar(&noTelegram, "no-telegram", false, "Disable Telegram notifications for this run")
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

func hkBotCommand() *cobra.Command {
	var (
		model       string
		pollTimeout time.Duration
		workTimeout time.Duration
		dryRun      bool
	)
	c := &cobra.Command{
		Use:   "bot",
		Short: "Run the workstation Telegram long-polling bot with 1:1 Housekeeper CLI commands (zero Hub containers)",
		Long: "Polls Telegram getUpdates directly from the workstation (reusing secrets/spoke-alertmanager.sops.yaml or " +
			"AITOWN_HOUSEKEEPER_TELEGRAM_* env overrides). Strictly enforces a fail-closed operator allowlist and runs " +
			"/work in non-interactive --auto PR-only mode (never mutates live VPSes, never approves/merges PRs).",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			repoDir := resolveRepoDir()
			creds, err := hkOps.resolveCreds(ctx, repoDir)
			if err != nil {
				return err
			}
			allowedUsers, err := hkOps.resolveAllowedUsers(creds)
			if err != nil {
				return err
			}
			ompBin, ompErr := hkOps.lookPath("omp")
			commands := housekeeper.BotMenuCommands()

			if dryRun {
				names := make([]string, 0, len(commands))
				for _, mc := range commands {
					names = append(names, "/"+mc.Command)
				}
				if flagJSON {
					return printJSON(map[string]any{
						"status":              "dry-run",
						"source":              creds.Source,
						"allowed_users_count": len(allowedUsers),
						"omp_available":       ompErr == nil,
						"commands":            commands,
					})
				}
				fmt.Fprintf(cmd.OutOrStdout(),
					"[dry-run] source=%s allowed_users=%d omp_available=%t\ncommands: %s\n",
					creds.Source, len(allowedUsers), ompErr == nil, strings.Join(names, ", "),
				)
				return nil
			}
			if ompErr != nil {
				return errors.New("omp not found on PATH; install oh-my-pi before running `aitown housekeeper bot`")
			}

			bot, err := housekeeper.NewBot(housekeeper.BotConfig{
				Creds:        creds,
				AllowedUsers: allowedUsers,
				PollTimeout:  pollTimeout,
				WorkTimeout:  workTimeout,
				DefaultModel: model,
				Logf: func(format string, args ...any) {
					fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)
				},
				Handlers: housekeeper.BotHandlers{
					Status: func(sctx context.Context, target string) (housekeeper.StatusSnapshot, error) {
						client, _, cerr := hkOps.loadClient()
						if cerr != nil {
							return housekeeper.StatusSnapshot{}, cerr
						}
						rep := hkOps.runDoctor(sctx, client, target)
						snap := housekeeper.StatusSnapshot{Report: rep}
						if target == "all" || target == "hub" {
							cts, psErr := hkOps.fetchHubPs(sctx, client)
							snap.Containers = cts
							snap.ContainersErr = errString(psErr)
						}
						return snap, nil
					},
					Defects: func(dctx context.Context, includeAll bool) ([]housekeeper.Defect, []housekeeper.ContainerStatus, error) {
						client, _, cerr := hkOps.loadClient()
						if cerr != nil {
							return nil, nil, cerr
						}
						defs, derr := hkOps.fetchDefects(dctx, client, includeAll)
						if derr != nil {
							return nil, nil, derr
						}
						cts, _ := hkOps.fetchHubPs(dctx, client)
						return defs, cts, nil
					},
					StartWork: func(wctx context.Context, req housekeeper.WorkRequest) (housekeeper.WorkOutcome, error) {
						sess, serr := prepareWorkSession(wctx, repoDir, req, true, true)
						if serr != nil {
							return housekeeper.WorkOutcome{}, serr
						}
						defer sess.cleanup()

						if nerr := hkOps.sendTelegram(wctx, creds, housekeeper.NotifyMessage{
							Event: housekeeper.EventStart,
							Title: sess.title,
							Body:  "Modo automático via Telegram bot (--auto, sem mutação ao vivo)",
						}); nerr != nil && wctx.Err() == nil {
							fmt.Fprintf(cmd.ErrOrStderr(), "housekeeper bot: start notification failed: %v\n", nerr)
						}
						out, rerr := hkOps.runOMPCapture(wctx, repoDir, ompBin, sess.ompArgs)
						return housekeeper.WorkOutcome{Title: sess.title, OutputSummary: out}, rerr
					},
				},
			})
			if err != nil {
				return err
			}

			runCtx, cancel := signalContext()
			defer cancel()
			fmt.Fprintf(cmd.ErrOrStderr(),
				"Housekeeper bot listening (source=%s, allowed_users=%d, poll=%s, work_timeout=%s). Press Ctrl+C to stop.\n",
				creds.Source, len(allowedUsers), pollTimeout, workTimeout,
			)
			return hkOps.runBot(runCtx, bot)
		},
	}
	c.Flags().StringVar(&model, "model", "", "Default omp model override for /work (provider/model)")
	c.Flags().DurationVar(&pollTimeout, "poll-timeout", 30*time.Second, "Telegram getUpdates long-poll timeout (1s-50s)")
	c.Flags().DurationVar(&workTimeout, "work-timeout", 30*time.Minute, "Maximum runtime for a single /work omp execution")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "Validate credentials, allowlist, omp availability, and commands without polling")
	return c
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
