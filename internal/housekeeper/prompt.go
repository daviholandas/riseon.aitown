package housekeeper

import (
	"fmt"
	"strings"
)

// PromptOptions configures the task brief handed to `omp`.
type PromptOptions struct {
	Defect          *Defect
	Problem         string
	Containers      []ContainerStatus
	ContainersError string
	Auto            bool
	LocalHub        bool
	TelegramEnabled bool
}

// BuildPrompt produces a concise, self-contained prompt for an `omp` Housekeeper session.
func BuildPrompt(opts PromptOptions) string {
	var b strings.Builder

	b.WriteString("# Housekeeper Task\n\n")
	switch {
	case opts.LocalHub && opts.Auto:
		b.WriteString("**Mode:** Hub-hosted non-interactive (`aitown-hk`, `--auto`). You run inside an isolated ephemeral git worktree on the Hub with NO `sudo`, NO Docker group, NO Hub `.env` access, and NO Telegram token. Diagnose read-only via `--local` commands, open a PR on `housekeeper/<slug>` if a repo fix is needed, and NEVER mutate live Hub/Spoke state (no `aitown housekeeper ops` or `apply`; `apply --dry-run` is fine) or approve/merge PRs.\n\n")
	case opts.LocalHub:
		b.WriteString("**Mode:** Hub-hosted interactive (`aitown-hk`, `omp`, directly or inside `hc`/`herdr`). You have NO `sudo`, NO Docker group, NO Hub `.env` access, and NO Telegram token. Diagnose read-only via `--local` commands. The only live mutations available are the fixed actions of `aitown housekeeper ops` and `aitown housekeeper apply`: run one only after the operator confirms it in this session. For anything else print the root cause and the exact command for the operator to run over `ops` SSH. Open PRs on `housekeeper/<slug>` without approving or merging.\n\n")
	case opts.Auto:
		b.WriteString("**Mode:** Non-interactive (`--auto`). Diagnose read-only, open a PR on a `housekeeper/<slug>` branch if a repo fix is needed, and NEVER mutate live Hub/Spoke VPS state or approve/merge PRs.\n\n")
	default:
		b.WriteString("**Mode:** Interactive (Orca terminal). Diagnose read-only first; ask for operator confirmation in this terminal before mutating live Hub/Spoke state; open PRs on `housekeeper/<slug>` without approving or merging.\n\n")
	}

	switch {
	case opts.Defect != nil:
		d := opts.Defect
		fmt.Fprintf(&b, "## Target Factory Defect: `%s`\n", d.ID)
		fmt.Fprintf(&b, "- **Title:** %s\n", Redact(d.Title))
		fmt.Fprintf(&b, "- **Status:** %s · **Priority:** P%d\n", d.Status, d.Priority)
		if strings.TrimSpace(d.LastFailureError) != "" {
			fmt.Fprintf(&b, "- **Last failure:** %s\n", Redact(d.LastFailureError))
		}
		if strings.TrimSpace(d.Body) != "" {
			fmt.Fprintf(&b, "\n### Card Body\n%s\n", Redact(d.Body))
		}
		if len(d.Comments) > 0 {
			b.WriteString("\n### Recent Comments\n")
			for _, c := range d.Comments {
				fmt.Fprintf(&b, "- **%s:** %s\n", c.Author, Redact(strings.TrimSpace(c.Body)))
			}
		}
		b.WriteByte('\n')
	case strings.TrimSpace(opts.Problem) != "":
		b.WriteString("## Target Incident / Problem\n")
		b.WriteString(Redact(strings.TrimSpace(opts.Problem)))
		b.WriteString("\n\n")
	}

	b.WriteString("## Live Hub Container Snapshot\n")
	switch {
	case strings.TrimSpace(opts.ContainersError) != "":
		fmt.Fprintf(&b, "- Could not read Hub containers: %s\n", Redact(strings.TrimSpace(opts.ContainersError)))
	case len(opts.Containers) == 0:
		b.WriteString("- No containers returned from Hub.\n")
	default:
		var unhealthy []ContainerStatus
		for _, c := range opts.Containers {
			if c.State != "running" {
				unhealthy = append(unhealthy, c)
			}
		}
		if len(unhealthy) > 0 {
			b.WriteString("**Attention — non-running containers detected:**\n")
			for _, c := range unhealthy {
				fmt.Fprintf(&b, "- `%s`: state=`%s` status=`%s`\n", c.Name, c.State, c.Status)
			}
			b.WriteByte('\n')
		}
		b.WriteString("All containers:\n")
		for _, c := range opts.Containers {
			fmt.Fprintf(&b, "- `%s`: %s (%s)\n", c.Name, c.State, c.Status)
		}
	}
	b.WriteByte('\n')

	b.WriteString("## Expected Deliverable\n")
	if opts.LocalHub {
		b.WriteString("1. Confirm the root cause using read-only local commands (`aitown housekeeper status --local --json`, `aitown housekeeper defects --local --json`, `aitown housekeeper logs <container> --local --tail 80`, and `aitown housekeeper inspect boards|cards <board>|card <board> <id>|hermes-status|spoke-k8s ...|spoke-forge ...|spoke-ci --local`).\n")
		b.WriteString("2. Do NOT attempt `ssh`, `sudo`, or direct Docker calls (they are blocked by isolation).\n")
		b.WriteString("3. For a repository fix: branch `housekeeper/<short-slug>` (the root-owned `pre-push` hook only permits `refs/heads/housekeeper/*`), make the minimal fix + focused test, verify with `CGO_ENABLED=0 go vet ./...`, `CGO_ENABLED=0 go test ./...` (or targeted packages), `uv --directory factory run --frozen --extra dashboard --extra dev pytest tests` when Factory changed, and `aitown security audit --static --json`, push, and open a PR with `gh pr create` (**never approve or merge**).\n")
		b.WriteString("4. Print the concise root cause, verification outputs, exact operator command for any live VPS recovery (if applicable), and PR URL (if opened) in your final output.\n")
		return b.String()
	}
	b.WriteString("1. Confirm the root cause using read-only commands (`./bin/aitown status --json`, `./bin/aitown ssh --target hub|spoke -- ...`).\n")
	if opts.TelegramEnabled {
		b.WriteString("2. Send a Telegram problem notification once root cause is identified: `./bin/aitown housekeeper notify --event problem --title \"...\" --body \"...\"`.\n")
	} else {
		b.WriteString("2. Telegram notifications are disabled for this run (`--no-telegram`).\n")
	}
	b.WriteString("3. For a repository fix: branch `housekeeper/<short-slug>`, make the minimal fix + focused test, pass `make cli-test`, `make factory-test`, and `./bin/aitown security audit --static --json`, push, and open a PR with `gh pr create` (**never approve or merge**).\n")
	if opts.TelegramEnabled {
		b.WriteString("4. Finish with `./bin/aitown housekeeper notify --event pr --title \"...\" --body \"...\" --pr \"<url>\"` (or `--event solution` for a confirmed live recovery).\n")
	} else {
		b.WriteString("4. Report root cause, fix, verification outputs, and PR URL (if opened) clearly in this terminal.\n")
	}
	return b.String()
}
