package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
	"github.com/spf13/cobra"
)

// housekeeperCommand is `aitown configure housekeeper`: the guided, idempotent setup of the opt-in Factory
// Housekeeper (ADR-0013). `init` creates and verifies every credential and writes the encrypted profiles, `protect`
// applies and proves the default-branch protection (housekeeper_protect.go), and `setup` runs both and prints what
// only the operator can still do.
func housekeeperCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "housekeeper",
		Short: "Set up the opt-in Factory Housekeeper (ADR-0013): credentials, encrypted profiles and branch protection",
		Long: "Guided setup of the Factory Housekeeper. Run `aitown configure housekeeper setup` for everything, or `init` / `protect` separately. " +
			"Every step is idempotent and resumable. Secrets are accepted only through a hidden terminal prompt, a --*-stdin flag or an " +
			"environment variable named by a --*-env flag; they are never printed and never appear in an argument.",
	}
	c.AddCommand(housekeeperSetupCommand(), housekeeperInitCommand(), housekeeperProtectCommand())
	return c
}

// hkInitFlags holds the flags of `init`; `setup` registers the same set.
type hkInitFlags struct {
	rotate          bool
	reconfigure     []string
	botStdin        bool
	botEnv          string
	telegramAPI     string
	discoverTimeout time.Duration
	chatID, userID  string
	forgeRepo       string
	forgeStdin      bool
	forgeEnv        string
	readStdin       bool
	readEnv         string
	skipRead        bool
	githubAPI       string
	minimaxStdin    bool
	minimaxEnv      string
	zaiStdin        bool
	zaiEnv          string
	model           string
	fallbackModel   string
	digestsRun      string
	age             string
	apply           bool
	dryRun          bool
}

func (f *hkInitFlags) register(c *cobra.Command) {
	fl := c.Flags()
	fl.BoolVar(&f.rotate, "rotate", false, "Regenerate the agent, poller and writer tokens and rewrite every dependent profile (default: reuse the existing tokens)")
	fl.StringSliceVar(&f.reconfigure, "reconfigure", nil, "Ask again for values an existing profile already holds: telegram, forge, forge-read, minimax, zai")
	fl.BoolVar(&f.botStdin, "telegram-bot-token-stdin", false, "Read the AITown Housekeeper bot token (BotFather) from stdin")
	fl.StringVar(&f.botEnv, "telegram-bot-token-env", "", "Name of an existing environment variable that holds the bot token")
	fl.StringVar(&f.telegramAPI, "telegram-api", "", "Telegram Bot API base URL (https; plain http only on loopback, for tests)")
	_ = fl.MarkHidden("telegram-api")
	fl.DurationVar(&f.discoverTimeout, "discover-timeout", secrets.DefaultHousekeeperDiscoverTimeout, "How long to wait for the operator's first message to the bot")
	fl.StringVar(&f.chatID, "operator-chat-id", "", "Numeric Telegram chat id of the operator (skips discovery; defaults to the user id)")
	fl.StringVar(&f.userID, "operator-user-id", "", "Numeric Telegram user id of the operator (skips discovery)")
	fl.StringVar(&f.forgeRepo, "forge-repo", "", "Factory repository <owner>/<repo> (default: the GitHub `origin` remote of this checkout)")
	fl.BoolVar(&f.forgeStdin, "forge-token-stdin", false, "Read the fine-grained GitHub token (Contents + Pull requests read/write) from stdin")
	fl.StringVar(&f.forgeEnv, "forge-token-env", "", "Name of an existing environment variable that holds the fine-grained GitHub token")
	fl.BoolVar(&f.readStdin, "forge-read-token-stdin", false, "Read the optional read-only GitHub token from stdin")
	fl.StringVar(&f.readEnv, "forge-read-token-env", "", "Name of an existing environment variable that holds the read-only GitHub token")
	fl.BoolVar(&f.skipRead, "skip-read-token", false, "Do not configure the optional read-only token (closures that need a merged PR are handed off to you)")
	fl.StringVar(&f.githubAPI, "github-api", "", "GitHub API base URL (https; plain http only on loopback, for tests)")
	_ = fl.MarkHidden("github-api")
	fl.BoolVar(&f.minimaxStdin, "minimax-key-stdin", false, "Read the dedicated MiniMax API key from stdin")
	fl.StringVar(&f.minimaxEnv, "minimax-key-env", "", "Name of an existing environment variable that holds the dedicated MiniMax API key")
	fl.BoolVar(&f.zaiStdin, "zai-key-stdin", false, "Read the dedicated Z.ai API key from stdin")
	fl.StringVar(&f.zaiEnv, "zai-key-env", "", "Name of an existing environment variable that holds the dedicated Z.ai API key")
	fl.StringVar(&f.model, "model", "", "HOUSEKEEPER_MODEL (primary) as <provider>/<model> on minimax-code or zai (default: the value in hub-core, else "+secrets.DefaultHousekeeperModel+"; not benchmark-backed)")
	fl.StringVar(&f.fallbackModel, "fallback-model", "", "HOUSEKEEPER_FALLBACK_MODEL as <provider>/<model> on the other provider than --model (default: the value in hub-core, else "+secrets.DefaultHousekeeperFallbackModel+"; not benchmark-backed)")
	fl.StringVar(&f.digestsRun, "digests-run", "", "Hub Images workflow run id to take the housekeeper image digests from (default: latest successful run on main)")
	fl.StringVar(&f.age, "age", "", "Age public recipient (defaults to $SOPS_AGE_RECIPIENTS or the local age key)")
	fl.BoolVar(&f.apply, "apply", false, "Also run `aitown configure secrets apply --target hub` afterwards")
	fl.BoolVar(&f.dryRun, "dry-run", false, "With --apply: verify and print what would be applied without streaming over SSH")
}

// secretFromSource returns the value of one secret input, or "" when the operator chose neither stdin nor an env var.
func secretFromSource(label string, fromStdin bool, envName string, stdin io.Reader) (string, error) {
	switch {
	case fromStdin && envName != "":
		return "", fmt.Errorf("%s: choose either its --*-stdin flag or its --*-env flag, not both", label)
	case fromStdin:
		raw, err := io.ReadAll(io.LimitReader(stdin, 8193))
		if err != nil || len(raw) > 8192 {
			return "", fmt.Errorf("%s: could not read a value of at most 8 KiB from stdin", label)
		}
		v := strings.TrimSpace(string(raw))
		if v == "" || strings.ContainsAny(v, "\r\n\x00") {
			return "", fmt.Errorf("%s: stdin must hold exactly one non-empty line", label)
		}
		return v, nil
	case envName != "":
		v := strings.TrimSpace(os.Getenv(envName))
		if v == "" {
			return "", fmt.Errorf("%s: environment variable %s is not set", label, envName)
		}
		return v, nil
	}
	return "", nil
}

// initOptions assembles the options of RunHousekeeperInit: secrets come from stdin or the named variables only.
func (f *hkInitFlags) initOptions(cmd *cobra.Command) (secrets.HousekeeperInitOptions, error) {
	var o secrets.HousekeeperInitOptions
	stdinUsers := 0
	for _, b := range []bool{f.botStdin, f.forgeStdin, f.readStdin, f.minimaxStdin, f.zaiStdin} {
		if b {
			stdinUsers++
		}
	}
	if stdinUsers > 1 {
		return o, errors.New("only one of --telegram-bot-token-stdin, --forge-token-stdin, --forge-read-token-stdin, --minimax-key-stdin and --zai-key-stdin can read stdin; pass the others with their --*-env flag")
	}
	if f.skipRead && (f.readStdin || f.readEnv != "") {
		return o, errors.New("--skip-read-token conflicts with a read-only token input")
	}
	for _, r := range f.reconfigure {
		switch r {
		case "telegram":
			o.ReplaceTelegram = true
		case "forge":
			o.ReplaceForgeToken = true
		case "forge-read":
			o.ReplaceForgeReadToken = true
		case "minimax":
			o.ReplaceMinimaxKey = true
		case "zai":
			o.ReplaceZaiKey = true
		default:
			return o, fmt.Errorf("--reconfigure %q: expected telegram, forge, forge-read, minimax or zai", r)
		}
	}
	env, _, err := setupEnv()
	if err != nil {
		return o, err
	}
	stdin := cmd.InOrStdin()
	var read = func(label string, fromStdin bool, envName string) (string, error) {
		return secretFromSource(label, fromStdin, envName, stdin)
	}
	if o.TelegramBotToken, err = read("Telegram bot token", f.botStdin, f.botEnv); err != nil {
		return o, err
	}
	if o.ForgeToken, err = read("forge token", f.forgeStdin, f.forgeEnv); err != nil {
		return o, err
	}
	if o.ForgeReadToken, err = read("read-only forge token", f.readStdin, f.readEnv); err != nil {
		return o, err
	}
	if o.MinimaxKey, err = read("MiniMax key", f.minimaxStdin, f.minimaxEnv); err != nil {
		return o, err
	}
	if o.ZaiKey, err = read("Z.ai key", f.zaiStdin, f.zaiEnv); err != nil {
		return o, err
	}
	// A missing age key is only an error when a profile actually has to be created; the core reports that.
	rec, _ := resolveAgeRecipient(f.age)

	prompt := newTerminalPromptIO()
	if flagJSON { // keep stdout a single JSON document
		prompt.out = os.Stderr
	}
	o.Repo, o.AgeRecipient, o.Rotate = env.RepoRoot, rec, f.rotate
	o.TelegramAPIBase, o.GitHubAPIBase, o.DiscoverTimeout = f.telegramAPI, f.githubAPI, f.discoverTimeout
	o.OperatorChatID, o.OperatorUserID = f.chatID, f.userID
	o.ForgeRepo, o.SkipReadToken, o.Model, o.FallbackModel, o.DigestsRunID = f.forgeRepo, f.skipRead, f.model, f.fallbackModel, f.digestsRun
	o.RunOmp = ompCatalogRunner()
	o.Prompt = prompt
	return o, nil
}

// ompCatalogRunner lets init check the model chain against omp's own catalog. It returns nil, which skips the check,
// when omp is not installed; the catalog is bundled with omp, so the listing needs no network.
func ompCatalogRunner() secrets.CommandRunner {
	if _, err := exec.LookPath("omp"); err != nil {
		return nil
	}
	return func(ctx context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		var stdout, stderr bytes.Buffer
		c := exec.CommandContext(ctx, name, args...)
		c.Stdout, c.Stderr = &stdout, &stderr
		err := c.Run()
		return stdout.String(), stderr.String(), err
	}
}

// hkInitOutput is the machine-readable result; it carries no secret.
type hkInitOutput struct {
	secrets.HousekeeperInitReport
	Apply       []secrets.ApplyResult `json:"apply,omitempty"`
	ApplyDryRun bool                  `json:"apply_dry_run,omitempty"`
	NextSteps   []string              `json:"next_steps"`
}

// applyHousekeeperToHub is the equivalent of `aitown configure secrets apply --target hub`.
func applyHousekeeperToHub(cmd *cobra.Command, dryRun bool) ([]secrets.ApplyResult, error) {
	var client *sshx.Client
	if !dryRun {
		c, _, err := loadClient()
		if err != nil {
			return nil, err
		}
		client = c
	}
	ctx, cancel := signalContext()
	defer cancel()
	return secrets.Apply(ctx, nil, client, "hub", resolveRepoDir(), dryRun)
}

// housekeeperNextSteps lists the commands that finish the rollout, in order.
func housekeeperNextSteps(rep secrets.HousekeeperInitReport, applied bool) []string {
	var steps []string
	if !applied {
		steps = append(steps, hubApplyCommand+" --dry-run", hubApplyCommand)
	}
	steps = append(steps, "aitown setup --role hub   # or: make hub-env-sync (applying replaces hub/.env; this restores DOCKER_GID and BROKER_SOCKET_GID)")
	if rep.Status != "ready" {
		return append(steps, "after a Hub Images run on main publishes the housekeeper images: aitown configure housekeeper init (rerun), then the steps below")
	}
	repo := rep.ForgeRepo
	return append(steps,
		"make hub-images-verify AITOWN_REPOSITORY="+repo,
		"make hub-images-pull AITOWN_REPOSITORY="+repo,
		"docker compose -f hub/compose.yaml up -d   # on the Hub",
		"docker compose -f hub/compose.yaml ps housekeeper-api housekeeper-poller housekeeper-gateway housekeeper-egress-proxy housekeeper-scheduler",
		fmt.Sprintf("send /status to @%s from the operator account: it answers `State: running`", rep.TelegramBot),
	)
}

func printInitText(out io.Writer, rep secrets.HousekeeperInitReport) {
	fmt.Fprintf(out, "\nHousekeeper credentials: %s\n", rep.Status)
	fmt.Fprintf(out, "  tokens   agent=%s poller=%s writer=%s\n", rep.Tokens["agent"], rep.Tokens["poller"], rep.Tokens["writer"])
	for _, n := range []string{secrets.HousekeeperAPIProfile, secrets.HousekeeperWriterProfile, secrets.HousekeeperPollerProfile, secrets.HousekeeperAgentProfile, secrets.HousekeeperGatewayProfile} {
		fmt.Fprintf(out, "  %-26s %s\n", n, rep.Profiles[n])
	}
	fmt.Fprintf(out, "  %-26s %s (model %s, fallback %s, repo %s, images %s)\n", "hub-core", rep.HubCore, rep.Model, rep.FallbackModel, rep.ForgeRepo, rep.HousekeeperImages)
}

func printList(out io.Writer, title string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintln(out, title)
	for i, s := range items {
		fmt.Fprintf(out, "  %d. %s\n", i+1, s)
	}
}

func housekeeperInitCommand() *cobra.Command {
	var f hkInitFlags
	c := &cobra.Command{
		Use:   "init",
		Args:  cobra.NoArgs,
		Short: "Create and verify every Housekeeper credential and write the encrypted profiles and hub-core keys",
		Long: "Generates the agent, poller and writer tokens (reused on rerun, regenerated with --rotate), verifies the dedicated Telegram bot " +
			"with getMe and discovers the operator by asking them to message it, verifies the fine-grained GitHub token against the factory " +
			"repository (push access required; a classic token whose account has admin or maintain is refused, and a fine-grained token of the owner is accepted only when capability probes prove it has no Administration), collects the dedicated MiniMax and Z.ai keys and the model chain " +
			"(a primary and a fallback on different providers among minimax-code and zai, each needing its provider's key), and writes " +
			"hub-housekeeper-{api,writer,poller,agent,gateway} plus COMPOSE_PROFILES, HOUSEKEEPER_MODEL, HOUSEKEEPER_FALLBACK_MODEL, HOUSEKEEPER_FORGE_REPO and the two " +
			"housekeeper image digests to hub-core. COMPOSE_PROFILES is added only once both digests exist; until a Hub Images run on main " +
			"publishes the images, everything else is written and the command can simply be rerun.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts, err := f.initOptions(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := signalContext()
			defer cancel()
			rep, err := secrets.RunHousekeeperInit(ctx, opts)
			if err != nil {
				return err
			}
			out := hkInitOutput{HousekeeperInitReport: rep}
			if f.apply {
				if out.Apply, err = applyHousekeeperToHub(cmd, f.dryRun); err != nil {
					return fmt.Errorf("profiles were written but applying them failed: %w", err)
				}
				out.ApplyDryRun = f.dryRun
			}
			out.NextSteps = housekeeperNextSteps(rep, f.apply && !f.dryRun)
			if flagJSON {
				return encodeJSON(cmd, out)
			}
			w := cmd.OutOrStdout()
			printInitText(w, rep)
			for _, r := range out.Apply {
				fmt.Fprintf(w, "  apply %-26s [%s] %-8s %s\n", r.Profile, r.Target, r.Status, r.Detail)
			}
			printList(w, "Still to do by hand:", rep.ManualRemainder)
			printList(w, "Next:", out.NextSteps)
			return nil
		},
	}
	f.register(c)
	return c
}

func housekeeperSetupCommand() *cobra.Command {
	var f hkInitFlags
	protect := housekeeperProtectCommand()
	c := &cobra.Command{
		Use:   "setup",
		Args:  cobra.NoArgs,
		Short: "Run init, then protect, then print only the steps that cannot be automated",
		Long: "Runs `init` and then `protect` with the flags of both, delivers the profiles when --apply is given (after the protection is in place), " +
			"and prints the short checklist of what only the operator can do (a spend limit at each LLM provider, and creating a missing BotFather bot " +
			"or GitHub token, which the prompts explain) plus the exact next commands.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts, err := f.initOptions(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := signalContext()
			defer cancel()
			rep, err := secrets.RunHousekeeperInit(ctx, opts)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if !flagJSON {
				printInitText(w, rep)
				fmt.Fprintln(w, "\n==> Branch protection")
			}

			// `setup` registers init's --forge-repo only; hand the same value to protect, whose flag has the same name.
			if v := strings.TrimSpace(f.forgeRepo); v != "" {
				if err := protect.Flags().Set("forge-repo", v); err != nil {
					return err
				}
			}
			var protectOut bytes.Buffer
			protect.SetContext(ctx)
			protect.SetErr(cmd.ErrOrStderr())
			if flagJSON {
				protect.SetOut(&protectOut)
			} else {
				protect.SetOut(w)
			}
			if protect.RunE == nil {
				return errors.New("the protect command has no RunE")
			}
			protectErr := protect.RunE(protect, nil)

			out := hkInitOutput{HousekeeperInitReport: rep}
			if protectErr == nil && f.apply {
				if out.Apply, err = applyHousekeeperToHub(cmd, f.dryRun); err != nil {
					return fmt.Errorf("credentials and protection are done but applying the profiles failed: %w", err)
				}
				out.ApplyDryRun = f.dryRun
			}
			out.NextSteps = housekeeperNextSteps(rep, f.apply && !f.dryRun && protectErr == nil)
			if flagJSON {
				result := map[string]any{"init": out, "protect": protectResultJSON(&protectOut, protectErr)}
				if err := encodeJSON(cmd, result); err != nil {
					return err
				}
			}
			if protectErr != nil {
				return fmt.Errorf("credentials are written, but branch protection did not complete (rerun `aitown configure housekeeper protect`; do not apply or enable the profile before it passes): %w", protectErr)
			}
			if !flagJSON {
				for _, r := range out.Apply {
					fmt.Fprintf(w, "  apply %-26s [%s] %-8s %s\n", r.Profile, r.Target, r.Status, r.Detail)
				}
				printList(w, "\nStill to do by hand (cannot be automated):", rep.ManualRemainder)
				printList(w, "\nNext:", out.NextSteps)
			}
			return nil
		},
	}
	f.register(c)
	// `setup` accepts every flag of `protect` too; flags with the same name are shared with init and must not collide.
	c.Flags().AddFlagSet(protect.Flags())
	return c
}

// protectResultJSON embeds the JSON the protect command wrote, or a status when it wrote none.
func protectResultJSON(buf *bytes.Buffer, runErr error) any {
	status := "completed"
	if runErr != nil {
		status = "failed"
	}
	raw := bytes.TrimSpace(buf.Bytes())
	if len(raw) > 0 && json.Valid(raw) {
		return json.RawMessage(raw)
	}
	res := map[string]any{"status": status}
	if runErr != nil {
		res["error"] = runErr.Error()
	}
	return res
}
