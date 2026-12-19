package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/tunnel"
)

// `aitown housekeeper ...` is the day-2 side of the opt-in Factory Housekeeper (ADR-0013): everything the operator can
// do through the Telegram bot, and the same agent on their own workstation, without the bot.
//
// The defect API is never published. Every command opens a short-lived pinned SSH port-forward to the API container
// on the Hub's `aitown-housekeeper-ops-net` (tunnel.HousekeeperAPIForward; the same docker-inspect-then-`ssh -L`
// mechanism `aitown tunnel` uses for the Hermes dashboard) and closes it before returning. Tokens come from the
// operator's decrypted SOPS profiles, are held in memory and travel only in an Authorization header: never in an
// argument, an environment variable or a log line.
//
//   - control calls (pause, resume, handoff, retry, applied) and the defect list use the poller-scope token from
//     `hub-housekeeper-poller`, with the operator's allowlisted Telegram user id and source=workstation;
//   - only `work` also reads the agent-scope token from `hub-housekeeper-agent`, and only for GET /v1/defects/<id>
//     (the redacted brief). The forge token in that profile is never read out.

const (
	hkOpsSource       = "workstation"
	hkOpsDialTimeout  = 20 * time.Second
	hkOpsHTTPTimeout  = 30 * time.Second
	hkOpsMaxBody      = 4 << 20
	hkDefaultPrimary  = "minimax-code/MiniMax-M4" // initial defaults, configurable and not benchmark-backed
	hkDefaultFallback = "zai/glm-5.4"
)

// hkOpsCreds are the in-memory credentials of one invocation. String() never reveals them.
type hkOpsCreds struct {
	PollerToken string
	AgentToken  string // only loaded for `work`
	UserID      string // allowlisted Telegram user id the API checks
	Model       string // primary `provider/model` for `work`
	Fallback    string // fallback `provider/model` for `work`
}

func (hkOpsCreds) String() string { return "hkOpsCreds{redacted}" }

// hkOpsDeps are the seams of the ops commands; tests replace them so nothing touches ssh, sops, python or omp.
type hkOpsDeps struct {
	// credentials decrypts the operator's profiles. needAgent adds the agent token and the model selection.
	credentials func(ctx context.Context, repoDir, userID string, needAgent bool) (hkOpsCreds, error)
	// openAPI opens the SSH port-forward and returns the API base URL and its cleanup.
	openAPI func(ctx context.Context) (string, func(), error)
	// lookPath resolves an executable (python3, omp).
	lookPath func(name string) (string, error)
	// run executes a non-interactive helper (the runner's python module) and returns its stdout.
	run func(ctx context.Context, spec hkOpsRun) (stdout string, err error)
	// launch runs omp interactively with the terminal inherited and returns its exit error.
	launch func(ctx context.Context, spec hkOpsRun) error
	// now is the clock behind workstation update ids.
	now func() time.Time
}

// hkOpsRun describes one subprocess. Env entries are appended to the inherited environment.
type hkOpsRun struct {
	Dir   string
	Env   []string
	Stdin []byte
	Name  string
	Args  []string
}

var hkOps = defaultHkOpsDeps()

func defaultHkOpsDeps() hkOpsDeps {
	return hkOpsDeps{
		credentials: loadHkOpsCreds,
		openAPI: func(ctx context.Context) (string, func(), error) {
			client, _, err := loadClient()
			if err != nil {
				return "", nil, err
			}
			addr, cleanup, err := tunnel.OpenHubForward(ctx, client, tunnel.HousekeeperAPIForward(), hkOpsDialTimeout)
			if err != nil {
				return "", nil, err
			}
			return "http://" + addr, cleanup, nil
		},
		lookPath: exec.LookPath,
		run: func(ctx context.Context, spec hkOpsRun) (string, error) {
			cmd := exec.CommandContext(ctx, spec.Name, spec.Args...)
			cmd.Dir = spec.Dir
			cmd.Env = append(os.Environ(), spec.Env...)
			if spec.Stdin != nil {
				cmd.Stdin = bytes.NewReader(spec.Stdin)
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				detail := strings.TrimSpace(stderr.String())
				if detail == "" {
					detail = err.Error()
				}
				return stdout.String(), errors.New(detail)
			}
			return stdout.String(), nil
		},
		launch: func(_ context.Context, spec hkOpsRun) error {
			cmd := exec.Command(spec.Name, spec.Args...) // not CommandContext: Ctrl-C belongs to omp, not to us
			cmd.Dir = spec.Dir
			cmd.Env = append(os.Environ(), spec.Env...)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			signal.Ignore(os.Interrupt)
			defer signal.Reset(os.Interrupt)
			return cmd.Run()
		},
		now: time.Now,
	}
}

// loadHkOpsCreds decrypts hub-housekeeper-poller (always), hub-housekeeper-agent (needAgent) and, best effort, the
// model selection from hub-core with `sops -d`; the plaintext stays in this process.
func loadHkOpsCreds(ctx context.Context, repoDir, userID string, needAgent bool) (hkOpsCreds, error) {
	return loadHkOpsCredsWith(ctx, nil, repoDir, userID, needAgent)
}

func loadHkOpsCredsWith(ctx context.Context, run secrets.CommandRunner, repoDir, userID string, needAgent bool) (hkOpsCreds, error) {
	profile := func(name string) (map[string]string, error) {
		prof, err := secrets.FindProfile(repoDir, name)
		if err != nil {
			return nil, err
		}
		plain, err := secrets.Decrypt(ctx, run, prof.FilePath)
		if err != nil {
			return nil, fmt.Errorf("%s (is the age key available? SOPS_AGE_KEY_FILE): %w", name, err)
		}
		return secrets.ValidateHousekeeperProfile(name, plain)
	}
	var c hkOpsCreds
	poller, err := profile(secrets.HousekeeperPollerProfile)
	if err != nil {
		return c, err
	}
	c.PollerToken = poller["HOUSEKEEPER_POLLER_TOKEN"]
	ids := strings.Split(poller["TELEGRAM_OPERATOR_USER_IDS"], ",")
	for i := range ids {
		ids[i] = strings.TrimSpace(ids[i])
	}
	switch {
	case userID == "":
		c.UserID = ids[0]
	case containsString(ids, userID):
		c.UserID = userID
	default:
		return c, fmt.Errorf("--operator-user-id %s is not in TELEGRAM_OPERATOR_USER_IDS of %s", userID, secrets.HousekeeperPollerProfile)
	}
	if !needAgent {
		return c, nil
	}
	agent, err := profile(secrets.HousekeeperAgentProfile)
	if err != nil {
		return c, err
	}
	c.AgentToken = agent["HOUSEKEEPER_AGENT_TOKEN"]
	if core, cErr := secrets.FindProfile(repoDir, "hub-core"); cErr == nil {
		if plain, dErr := secrets.Decrypt(ctx, run, core.FilePath); dErr == nil {
			if vals, vErr := secrets.EnvValues(plain); vErr == nil {
				c.Model, c.Fallback = strings.TrimSpace(vals["HOUSEKEEPER_MODEL"]), strings.TrimSpace(vals["HOUSEKEEPER_FALLBACK_MODEL"])
			}
		}
	}
	return c, nil
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------------------------------- API client

// hkAPI talks to the defect API through the forwarded loopback address. Its errors are scrubbed of every token.
type hkAPI struct {
	base   string
	client *http.Client
	tokens []string
}

var hkErrCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

type hkAPIError struct {
	Status int
	Code   string
}

func (e *hkAPIError) Error() string {
	return fmt.Sprintf("housekeeper API answered %d %s", e.Status, e.Code)
}

func newHkAPI(base string, tokens ...string) *hkAPI {
	return &hkAPI{base: strings.TrimRight(base, "/"), client: &http.Client{Timeout: hkOpsHTTPTimeout}, tokens: tokens}
}

func (a *hkAPI) scrub(s string) string {
	for _, t := range a.tokens {
		if t != "" {
			s = strings.ReplaceAll(s, t, "[REDACTED]")
		}
	}
	return s
}

// do sends one request and returns the raw response body of a 2xx answer.
func (a *hkAPI) do(ctx context.Context, method, path, token string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, errors.New(a.scrub(err.Error()))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, hkOpsMaxBody))
	if err != nil {
		return nil, errors.New(a.scrub(err.Error()))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		// The code is a short snake_case word; anything else is not echoed (it could carry anything).
		if !hkErrCode.MatchString(e.Error) {
			e.Error = "error"
		}
		return nil, &hkAPIError{Status: resp.StatusCode, Code: e.Error}
	}
	return raw, nil
}

// updateIDs hands out strictly increasing workstation update ids. The API keeps this source in its own id space
// (>= 2^40, Telegram's ids are 32-bit), and Unix microseconds start above that.
var lastUpdateID atomic.Int64

func nextWorkstationUpdateID(now time.Time) int64 {
	for {
		prev := lastUpdateID.Load()
		next := now.UnixMicro()
		if next <= prev {
			next = prev + 1
		}
		if lastUpdateID.CompareAndSwap(prev, next) {
			return next
		}
	}
}

func (a *hkAPI) operatorBody(c hkOpsCreds, action string, now time.Time) map[string]any {
	uid, _ := strconv.ParseInt(c.UserID, 10, 64)
	return map[string]any{
		"update_id":        nextWorkstationUpdateID(now),
		"telegram_user_id": uid,
		"action":           action,
		"source":           hkOpsSource,
	}
}

type hkDefect struct {
	ID          string          `json:"id"`
	Title       string          `json:"title"`
	Status      string          `json:"status"`
	Category    string          `json:"category"`
	Attempts    int             `json:"attempts"`
	AttemptCap  int             `json:"attempt_cap"`
	Lease       json.RawMessage `json:"lease"`
	Handoff     bool            `json:"handoff"`
	Deferred    json.RawMessage `json:"deferred"`
	ApplyState  string          `json:"apply_state"`
	NextCheckAt *int64          `json:"next_check_after"`
}

func (d hkDefect) state() string {
	switch {
	case hasJSON(d.Lease):
		return "leased"
	case d.Handoff:
		return "handoff"
	case hasJSON(d.Deferred):
		return "deferred"
	default:
		return "idle"
	}
}

func hasJSON(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

type hkList struct {
	Paused          bool       `json:"paused"`
	SnapshotTakenAt int64      `json:"snapshot_taken_at"`
	Defects         []hkDefect `json:"defects"`
}

func (a *hkAPI) list(ctx context.Context, token string) (hkList, error) {
	raw, err := a.do(ctx, http.MethodGet, "/v1/defects", token, nil)
	if err != nil {
		return hkList{}, err
	}
	var l hkList
	if err := json.Unmarshal(raw, &l); err != nil {
		return hkList{}, fmt.Errorf("decode defect list: %w", err)
	}
	return l, nil
}

// withAPI opens the forward, runs fn and always closes the forward.
func withAPI(ctx context.Context, errOut io.Writer, fn func(*hkAPI) error, tokens ...string) error {
	fmt.Fprintln(errOut, "Opening an SSH port-forward to the Hub's housekeeper API (the API is never published)...")
	base, cleanup, err := hkOps.openAPI(ctx)
	if err != nil {
		return err
	}
	defer cleanup()
	return fn(newHkAPI(base, tokens...))
}

// ---------------------------------------------------------------------------------------------------- commands

// housekeeperOpsCommand is the top-level `aitown housekeeper` group (day-2 operations), a sibling of `factory` and
// not part of `aitown configure housekeeper` (setup).
func housekeeperOpsCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "housekeeper",
		Short: "Operate the Factory Housekeeper: status, defects, pause/resume, hand-offs, and work a defect on this workstation",
		Long: "Day-2 operation of the opt-in Factory Housekeeper (ADR-0013) without the Telegram bot, over a short-lived SSH " +
			"port-forward to the Hub's defect API (never published). Tokens come from the decrypted SOPS profiles " +
			"hub-housekeeper-poller (control calls) and hub-housekeeper-agent (read-only defect brief for `work`) and never " +
			"appear in an argument or in output. Calls identify as source=workstation with your allowlisted Telegram user id. " +
			"Setup lives under `aitown configure housekeeper`.",
	}
	var userID string
	c.PersistentFlags().StringVar(&userID, "operator-user-id", "", "Telegram user id to act as (default: the first id of TELEGRAM_OPERATOR_USER_IDS)")
	c.AddCommand(
		hkStatusCommand(&userID), hkDefectsCommand(&userID),
		hkControlCommand("pause", "Pause the Housekeeper: no new leases until resumed", &userID),
		hkControlCommand("resume", "Resume a paused Housekeeper", &userID),
		hkInputCommand("handoff", "Take a defect away from the runner (revokes a live lease; the runner will not pick it again)", &userID),
		hkInputCommand("retry", "Give a handed-off or deferred defect back to the runner (revokes a live lease)", &userID),
		hkInputCommand("applied", "Record that you applied the operator checklist of a defect", &userID),
		hkWorkCommand(&userID),
	)
	return c
}

func hkEmit(cmd *cobra.Command, v any, text func(io.Writer)) error {
	out := cmd.OutOrStdout()
	if flagJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	text(out)
	return nil
}

func hkStatusCommand(userID *string) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Args:  cobra.NoArgs,
		Short: "Show whether the Housekeeper is paused and how many defects are in each state",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := signalContext()
			defer cancel()
			creds, err := hkOps.credentials(ctx, resolveRepoDir(), *userID, false)
			if err != nil {
				return err
			}
			var l hkList
			if err := withAPI(ctx, cmd.ErrOrStderr(), func(a *hkAPI) (e error) { l, e = a.list(ctx, creds.PollerToken); return }, creds.PollerToken); err != nil {
				return err
			}
			counts := map[string]int{}
			pending := 0
			for _, d := range l.Defects {
				counts[d.state()]++
				if d.ApplyState == "pending_apply" {
					pending++
				}
			}
			summary := map[string]any{"paused": l.Paused, "snapshot_taken_at": l.SnapshotTakenAt, "defects": len(l.Defects), "states": counts, "pending_apply": pending}
			return hkEmit(cmd, summary, func(w io.Writer) {
				state := "running"
				if l.Paused {
					state = "PAUSED"
				}
				fmt.Fprintf(w, "Housekeeper: %s\n", state)
				if l.SnapshotTakenAt > 0 {
					fmt.Fprintf(w, "Board snapshot: %s ago\n", time.Since(time.Unix(l.SnapshotTakenAt, 0)).Round(time.Second))
				} else {
					fmt.Fprintln(w, "Board snapshot: none yet")
				}
				fmt.Fprintf(w, "Defects: %d (leased %d, handed off %d, deferred %d, idle %d); %d waiting to be applied to the board\n",
					len(l.Defects), counts["leased"], counts["handoff"], counts["deferred"], counts["idle"], pending)
			})
		},
	}
}

func hkDefectsCommand(userID *string) *cobra.Command {
	return &cobra.Command{
		Use:   "defects",
		Args:  cobra.NoArgs,
		Short: "List the defects the Housekeeper knows about and what state each is in",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := signalContext()
			defer cancel()
			creds, err := hkOps.credentials(ctx, resolveRepoDir(), *userID, false)
			if err != nil {
				return err
			}
			var l hkList
			if err := withAPI(ctx, cmd.ErrOrStderr(), func(a *hkAPI) (e error) { l, e = a.list(ctx, creds.PollerToken); return }, creds.PollerToken); err != nil {
				return err
			}
			rows := l.Defects
			sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
			return hkEmit(cmd, l, func(w io.Writer) {
				if l.Paused {
					fmt.Fprintln(w, "Housekeeper is PAUSED")
				}
				tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tSTATUS\tCATEGORY\tSTATE\tATTEMPTS\tAPPLY\tTITLE")
				for _, d := range rows {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d/%d\t%s\t%s\n", d.ID, d.Status, d.Category, d.state(), d.Attempts, d.AttemptCap, d.ApplyState, truncateRunes(d.Title, 60))
				}
				_ = tw.Flush()
				if len(rows) == 0 {
					fmt.Fprintln(w, "No defects.")
				}
			})
		},
	}
}

func truncateRunes(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n-1]) + "…"
}

func hkControlCommand(action, short string, userID *string) *cobra.Command {
	return &cobra.Command{
		Use:   action,
		Args:  cobra.NoArgs,
		Short: short,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := signalContext()
			defer cancel()
			creds, err := hkOps.credentials(ctx, resolveRepoDir(), *userID, false)
			if err != nil {
				return err
			}
			var resp map[string]any
			err = withAPI(ctx, cmd.ErrOrStderr(), func(a *hkAPI) error {
				raw, e := a.do(ctx, http.MethodPost, "/v1/control", creds.PollerToken, a.operatorBody(creds, action, hkOps.now()))
				if e != nil {
					return e
				}
				return json.Unmarshal(raw, &resp)
			}, creds.PollerToken)
			if err != nil {
				return err
			}
			return hkEmit(cmd, resp, func(w io.Writer) {
				if paused, _ := resp["paused"].(bool); paused {
					fmt.Fprintln(w, "Housekeeper paused: no new runs start. `aitown housekeeper resume` lifts it.")
				} else {
					fmt.Fprintln(w, "Housekeeper resumed.")
				}
			})
		},
	}
}

func hkInputCommand(action, short string, userID *string) *cobra.Command {
	return &cobra.Command{
		Use:   action + " <defect-id>",
		Args:  cobra.ExactArgs(1),
		Short: short,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := signalContext()
			defer cancel()
			creds, err := hkOps.credentials(ctx, resolveRepoDir(), *userID, false)
			if err != nil {
				return err
			}
			var resp map[string]any
			err = withAPI(ctx, cmd.ErrOrStderr(), func(a *hkAPI) error {
				var e error
				resp, e = hkOperatorInput(ctx, a, creds, args[0], action, "")
				return e
			}, creds.PollerToken)
			if err != nil {
				return err
			}
			return hkEmit(cmd, resp, func(w io.Writer) {
				fmt.Fprintf(w, "%s recorded for %s", action, args[0])
				if revoked, _ := resp["lease_revoked"].(bool); revoked {
					fmt.Fprint(w, " (the live runner lease was revoked)")
				}
				fmt.Fprintln(w)
			})
		},
	}
}

func hkOperatorInput(ctx context.Context, a *hkAPI, creds hkOpsCreds, defectID, action, text string) (map[string]any, error) {
	body := a.operatorBody(creds, action, hkOps.now())
	if text != "" {
		body["text"] = text
	}
	raw, err := a.do(ctx, http.MethodPost, "/v1/defects/"+pathEscape(defectID)+"/operator-input", creds.PollerToken, body)
	if err != nil {
		return nil, err
	}
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

func pathEscape(s string) string { return url.PathEscape(s) }

// ---------------------------------------------------------------------------------------------------- work

type hkWorkOptions struct {
	defectID, repoDir, model, fallback string
	noClaim                            bool
	pythonBin, ompBin                  string
}

func hkWorkCommand(userID *string) *cobra.Command {
	var o hkWorkOptions
	c := &cobra.Command{
		Use:   "work <defect-id>",
		Args:  cobra.ExactArgs(1),
		Short: "Work a defect yourself: fetch its brief, protect it from the runner, and start interactive omp on this workstation",
		Long: "Fetches the redacted defect brief (read-only, agent token, over an SSH port-forward), renders the same task.md the " +
			"sandboxed runner gets by calling `python3 -m housekeeper_runner brief`, renders your omp overlay with " +
			"`python3 -m housekeeper_runner omp-config --mode workstation`, hands the defect off so the runner will not pick it, " +
			"and then starts interactive `omp --config <overlay> @task.md` in the repository checkout using YOUR omp login " +
			"(MiniMax and Z.ai). There is no gateway, no placeholder key and no sandbox restriction. Release the defect afterwards " +
			"with `aitown housekeeper retry <id>` (give it back to the runner) or `applied <id>`; --no-claim skips the hand-off.",
		RunE: func(cmd *cobra.Command, args []string) error {
			o.defectID = args[0]
			ctx, cancel := signalContext()
			defer cancel()
			return runHkWork(ctx, cmd, o, *userID)
		},
	}
	fl := c.Flags()
	fl.StringVar(&o.repoDir, "repo-dir", "", "Repository checkout omp starts in (default: the current directory)")
	fl.BoolVar(&o.noClaim, "no-claim", false, "Do not hand the defect off to protect it from the runner (you accept a concurrent run)")
	fl.StringVar(&o.model, "model", "", "Primary model `provider/model` (default: HOUSEKEEPER_MODEL of hub-core, else "+hkDefaultPrimary+")")
	fl.StringVar(&o.fallback, "fallback-model", "", "Fallback model of the other provider (default: HOUSEKEEPER_FALLBACK_MODEL of hub-core, else "+hkDefaultFallback+")")
	fl.StringVar(&o.pythonBin, "python", "python3", "Python interpreter used to run the runner module")
	fl.StringVar(&o.ompBin, "omp", "omp", "omp executable")
	return c
}

func runHkWork(ctx context.Context, cmd *cobra.Command, o hkWorkOptions, userID string) error {
	errOut := cmd.ErrOrStderr()
	aitownRepo := resolveRepoDir()
	runnerDir := filepath.Join(aitownRepo, "factory", "housekeeper", "runner")
	if st, err := os.Stat(filepath.Join(runnerDir, "housekeeper_runner")); err != nil || !st.IsDir() {
		return fmt.Errorf("the runner module is not under %s: run from the aitown checkout or pass --repo", runnerDir)
	}
	checkout := o.repoDir
	if checkout == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		checkout = wd
	}
	checkout, err := filepath.Abs(checkout)
	if err != nil {
		return err
	}
	if st, err := os.Stat(checkout); err != nil || !st.IsDir() {
		return fmt.Errorf("--repo-dir %s is not a directory", checkout)
	}
	python, err := hkOps.lookPath(o.pythonBin)
	if err != nil {
		return fmt.Errorf("%s not found on PATH (needed to run the runner's renderer): %w", o.pythonBin, err)
	}
	omp, err := hkOps.lookPath(o.ompBin)
	if err != nil {
		return fmt.Errorf("%s not found on PATH: install omp and log in to MiniMax and Z.ai first: %w", o.ompBin, err)
	}

	creds, err := hkOps.credentials(ctx, aitownRepo, userID, true)
	if err != nil {
		return err
	}
	primary, fallback := hkFirstNonEmpty(o.model, creds.Model, hkDefaultPrimary), hkFirstNonEmpty(o.fallback, creds.Fallback, hkDefaultFallback)

	tmp, err := os.MkdirTemp("", "aitown-housekeeper-work-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	taskPath, overlayPath := filepath.Join(tmp, "task.md"), filepath.Join(tmp, "omp-overlay.yml")
	pyEnv := []string{"PYTHONPATH=" + runnerDir, "PYTHONDONTWRITEBYTECODE=1"}
	if prev := os.Getenv("PYTHONPATH"); prev != "" {
		pyEnv[0] += string(os.PathListSeparator) + prev
	}

	claimed := false
	err = withAPI(ctx, errOut, func(a *hkAPI) error {
		raw, e := a.do(ctx, http.MethodGet, "/v1/defects/"+pathEscape(o.defectID), creds.AgentToken, nil)
		if e != nil {
			return fmt.Errorf("fetch defect %s: %w", o.defectID, e)
		}
		if _, e := hkOps.run(ctx, hkOpsRun{Dir: checkout, Env: pyEnv, Stdin: raw, Name: python,
			Args: []string{"-m", "housekeeper_runner", "brief", "--repo-dir", checkout, "--out", taskPath}}); e != nil {
			return fmt.Errorf("render the task with the runner module: %w", e)
		}
		overlay, e := hkOps.run(ctx, hkOpsRun{Dir: checkout, Env: pyEnv, Name: python,
			Args: []string{"-m", "housekeeper_runner", "omp-config", "--mode", "workstation", "--primary", primary, "--fallback", fallback}})
		if e != nil {
			return fmt.Errorf("render the omp overlay with the runner module: %w", e)
		}
		if e := os.WriteFile(overlayPath, []byte(overlay), 0o600); e != nil {
			return e
		}
		if o.noClaim {
			fmt.Fprintf(errOut, "WARNING: --no-claim: %s is NOT protected; the runner may pick it up while you work.\n", o.defectID)
			return nil
		}
		// Protect the defect BEFORE omp starts: a handoff revokes a live lease and keeps the runner from leasing it.
		if _, e := hkOperatorInput(ctx, a, creds, o.defectID, "handoff",
			"Claimed for an interactive workstation session (aitown housekeeper work); the runner will not pick this defect until it is released."); e != nil {
			return fmt.Errorf("hand off %s before working it: %w", o.defectID, e)
		}
		claimed = true
		return nil
	}, creds.PollerToken, creds.AgentToken)
	if err != nil {
		return err
	}
	if claimed {
		fmt.Fprintf(errOut, "Handed off %s: the runner will not pick it while you work. Release it afterwards with `aitown housekeeper retry %s` (or `applied %s`).\n",
			o.defectID, o.defectID, o.defectID)
	}
	fmt.Fprintf(errOut, "Starting interactive omp in %s with models %s (fallback %s), using your own omp login.\n", checkout, primary, fallback)
	if err := hkOps.launch(ctx, hkOpsRun{Dir: checkout, Name: omp, Args: []string{"--config", overlayPath, "@" + taskPath}}); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			fmt.Fprintf(errOut, "omp exited with status %d.\n", ee.ExitCode())
		}
		return fmt.Errorf("omp: %w", err)
	}
	if claimed {
		fmt.Fprintf(errOut, "omp finished. %s is still handed off: `aitown housekeeper retry %s` returns it to the runner, `applied %s` records your fix.\n",
			o.defectID, o.defectID, o.defectID)
	}
	return nil
}

func hkFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
