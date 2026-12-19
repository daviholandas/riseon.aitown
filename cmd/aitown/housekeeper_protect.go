package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/housekeeperprotect"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/spf13/cobra"
)

const maxTokenInputBytes = 4096

var (
	// housekeeperProtectAPIBase is empty in production (api.github.com). Tests point it at a fake server; there is
	// deliberately no flag or environment variable for it.
	housekeeperProtectAPIBase = ""
	// housekeeperProtectOrigin returns the git origin URL of the checkout; replaced in tests.
	housekeeperProtectOrigin = gitOriginURL
	// housekeeperProtectRunner runs sops; nil uses the real one. Replaced in tests.
	housekeeperProtectRunner secrets.CommandRunner
)

func gitOriginURL(ctx context.Context, dir string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return "", errors.New("cannot read the git origin of this checkout; pass --forge-repo <owner/repo>")
	}
	return strings.TrimSpace(string(out)), nil
}

// housekeeperProtectCommand applies and verifies default-branch protection for the Factory Housekeeper (ADR-0013
// section 1). Flag state lives in the closure so `configure housekeeper setup` can copy the flags and call RunE.
func housekeeperProtectCommand() *cobra.Command {
	var (
		repoFlag, branch        string
		adminStdin, runnerStdin bool
		live, verifyOnly        bool
		checks                  []string
		reviews                 int
	)
	cmd := &cobra.Command{
		Use: "protect", Args: cobra.NoArgs,
		Short: "Apply and verify default-branch protection for the Housekeeper (GitHub; the ADR-0013 protected-merge demonstration)",
		Long: "Applies branch protection on the repository's default branch with your own administrator token (required pull-request review with " +
			"CODEOWNERS review, required status checks, no force pushes or deletions, enforced for administrators, stale approvals dismissed) " +
			"and then verifies it. Verification always runs and decides the exit status: the effective protection and rulesets (no bypass for the " +
			"runner or a wildcard), CODEOWNERS (exists, owners resolve, protected paths covered) and the runner token scope (can push, cannot " +
			"administer: proven by capability probes, because a repository owner's own fine-grained token always reads as admin). With --live it also demonstrates, on a throwaway probe branch protected with the same payload, that the runner token's push " +
			"is refused and, when the accounts differ, its merge too (in single-owner mode the merge is recorded as a finding); the default " +
			"branch is never written by that probe.\n\n" +
			"Tokens are never accepted as arguments: the administrator token comes from --admin-token-stdin, the GITHUB_TOKEN variable or a hidden " +
			"prompt; the runner token from --runner-token-stdin or the encrypted hub-housekeeper-agent profile. Only one of the two may come from " +
			"stdin. Only api.github.com is contacted. The default required checks are the stable pull-request jobs of the repository's workflows " +
			"(path-filtered and matrix jobs, such as the image builds, are not required because a check that does not always report would block " +
			"every pull request); override with --check.\n\n" +
			"Single-owner mode: when the runner token is a fine-grained token of the same account as the administrator token (a repository " +
			"with one owner), the runner could merge its own pull request, and GitHub never lets an author approve their own pull request. " +
			"The default then requires a pull request with no required approval (--require-reviews 0, no CODEOWNERS approval); the merge " +
			"gate is you merging manually. A separate machine account or a GitHub App restores a technical merge gate. An explicit " +
			"--require-reviews always wins.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if adminStdin && runnerStdin {
				return errors.New("--admin-token-stdin and --runner-token-stdin cannot both read stdin: pass the runner token from the encrypted profile, or set GITHUB_TOKEN for the administrator token")
			}
			ctx := cmd.Context()
			if ctx == nil {
				var cancel context.CancelFunc
				ctx, cancel = signalContext()
				defer cancel()
			}
			repoDir := resolveRepoDir()

			target := strings.TrimSpace(repoFlag)
			if target == "" {
				origin, err := housekeeperProtectOrigin(ctx, repoDir)
				if err != nil {
					return err
				}
				target = origin
			}
			owner, repo, err := housekeeperprotect.ParseRepo(target)
			if err != nil {
				return err
			}

			adminTok, err := housekeeperAdminToken(cmd, adminStdin)
			if err != nil {
				return err
			}
			var runnerTok, readTok, readNote string
			if runnerStdin {
				if runnerTok, err = readTokenLine(cmd.InOrStdin(), "runner"); err != nil {
					return err
				}
				// The read-only token is best effort when the runner token was given explicitly.
				if readTok, _, err = profileToken(ctx, repoDir, secrets.HousekeeperAPIProfile, "HOUSEKEEPER_FORGE_READ_TOKEN"); err != nil {
					readTok, readNote = "", err.Error()
				}
			} else {
				var found bool
				if runnerTok, found, err = profileToken(ctx, repoDir, secrets.HousekeeperAgentProfile, "HOUSEKEEPER_FORGE_TOKEN"); err != nil {
					return err
				}
				if !found {
					runnerTok = ""
				} else if readTok, _, err = profileToken(ctx, repoDir, secrets.HousekeeperAPIProfile, "HOUSEKEEPER_FORGE_READ_TOKEN"); err != nil {
					return err
				}
			}

			var requireReviews *int
			if cmd.Flags().Changed("require-reviews") {
				requireReviews = &reviews
			}
			rep, err := housekeeperprotect.Run(ctx, housekeeperprotect.Options{
				Owner: owner, Repo: repo, Branch: branch, RequireReviews: requireReviews,
				AdminToken: adminTok, RunnerToken: runnerTok, ReadToken: readTok, ReadTokenNote: readNote,
				RequiredChecks: checks, VerifyOnly: verifyOnly, Live: live,
				BaseURL: housekeeperProtectAPIBase,
			})
			if err != nil {
				return err
			}
			if flagJSON {
				if err := encodeJSON(cmd, rep); err != nil {
					return err
				}
			} else {
				printProtectReport(cmd.OutOrStdout(), rep)
			}
			if rep.Failed() {
				return errors.New("housekeeper protection verification failed")
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&repoFlag, "forge-repo", "", "GitHub repository as owner/repo (default: the git origin of this checkout; other hosts are refused)")
	f.StringVar(&branch, "branch", "", "Branch to protect; must be the repository's default branch (default: the default branch)")
	f.BoolVar(&adminStdin, "admin-token-stdin", false, "Read your administrator token from stdin (otherwise GITHUB_TOKEN, or a hidden prompt on a terminal)")
	f.BoolVar(&runnerStdin, "runner-token-stdin", false, "Read the runner (HOUSEKEEPER_FORGE_TOKEN) token from stdin instead of the encrypted hub-housekeeper-agent profile")
	f.StringArrayVar(&checks, "check", nil, "Required status check context (repeatable); default: the stable pull-request jobs of the repository's workflows plus the checks already required")
	f.IntVar(&reviews, "require-reviews", 1, "Approving reviews to require (0-6). Default: 1, or 0 in single-owner mode (the runner token belongs to the administrator account)")
	f.BoolVar(&live, "live", false, "Also demonstrate on a throwaway probe branch that the runner token cannot push or (with distinct accounts) merge (never writes the default branch)")
	f.BoolVar(&verifyOnly, "verify-only", false, "Do not change anything: only verify")
	return cmd
}

// housekeeperAdminToken resolves the operator's administrator token: stdin, then GITHUB_TOKEN, then a hidden prompt.
func housekeeperAdminToken(cmd *cobra.Command, fromStdin bool) (string, error) {
	if fromStdin {
		return readTokenLine(cmd.InOrStdin(), "administrator")
	}
	if t := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); t != "" {
		return validateTokenShape(t, "GITHUB_TOKEN")
	}
	p := newTerminalPromptIO()
	if flagJSON || !p.IsTTY() {
		return "", errors.New("an administrator token is required: pass --admin-token-stdin or set GITHUB_TOKEN (a prompt is only offered on a terminal without --json)")
	}
	t, err := p.ReadSecret("GitHub administrator token (hidden; Administration read/write on the repository)")
	if err != nil {
		return "", err
	}
	return validateTokenShape(t, "the prompt")
}

// readTokenLine reads one token from the first line of r.
func readTokenLine(r io.Reader, what string) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(r, maxTokenInputBytes)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read %s token from stdin: %w", what, err)
	}
	return validateTokenShape(strings.TrimSpace(line), what+" token on stdin")
}

func validateTokenShape(t, source string) (string, error) {
	t = strings.TrimSpace(t)
	if t == "" || len(t) > 1024 || strings.ContainsAny(t, " \t\r\n\"'") {
		return "", fmt.Errorf("%s is empty or not a single-line token", source)
	}
	return t, nil
}

// profileToken decrypts a housekeeper profile and returns one of its values. found is false when the profile file
// does not exist or the key is unset; an existing profile that cannot be decrypted or validated is an error.
func profileToken(ctx context.Context, repoDir, profile, key string) (token string, found bool, err error) {
	prof, err := secrets.FindProfile(repoDir, profile)
	if err != nil {
		return "", false, err
	}
	if _, statErr := os.Stat(prof.FilePath); errors.Is(statErr, os.ErrNotExist) {
		return "", false, nil
	}
	text, err := secrets.Decrypt(ctx, housekeeperProtectRunner, prof.FilePath)
	if err != nil {
		return "", false, err
	}
	vals, err := secrets.ValidateHousekeeperProfile(profile, text)
	if err != nil {
		return "", false, err
	}
	t := strings.TrimSpace(vals[key])
	return t, t != "", nil
}

func printProtectReport(w io.Writer, rep *housekeeperprotect.Report) {
	fmt.Fprintf(w, "Housekeeper protection for %s (branch %s, %s)\n", rep.Repo, rep.Branch, rep.Mode)
	for _, s := range rep.Steps {
		fmt.Fprintf(w, "\n[%s] %s\n", strings.ToUpper(s.Status), s.Title)
		if s.Detail != "" {
			fmt.Fprintf(w, "    %s\n", s.Detail)
		}
		for _, a := range s.Assertions {
			mark := "ok  "
			if !a.Passed {
				mark = "FAIL"
			}
			fmt.Fprintf(w, "    %s %s: %s\n", mark, a.Name, a.Detail)
		}
	}
	if len(rep.Remaining) > 0 {
		fmt.Fprintln(w, "\nStill to do:")
		for _, r := range rep.Remaining {
			fmt.Fprintf(w, "  - %s\n", r)
		}
	}
	fmt.Fprintf(w, "\nResult: %s\n", rep.Status)
}
