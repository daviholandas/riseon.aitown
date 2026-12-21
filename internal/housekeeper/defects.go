// Package housekeeper implements the lean, workstation/Orca-side Housekeeper (ADR-0013):
// read-only defect and Hub container inspection over SSH, Telegram notifications reusing the
// existing alerting bot, and task prompt assembly for interactive or print-mode `omp`.
package housekeeper

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

const (
	// FactoryVolume is the Docker volume holding Hermes state and the factory Kanban SQLite DB.
	FactoryVolume = "aitown-hub_hermes-home"
	// FactoryKanbanRelPath is the path to the factory board database inside FactoryVolume.
	FactoryKanbanRelPath = "kanban/boards/factory/kanban.db"
)

var defectIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{2,64}$`)

// Comment is a single comment attached to a factory defect card.
type Comment struct {
	Author    string `json:"author"`
	Body      string `json:"body"`
	CreatedAt int64  `json:"created_at"`
}

// Defect represents one card from the Hub's `factory` Kanban board.
type Defect struct {
	ID               string    `json:"id"`
	Status           string    `json:"status"`
	Priority         int       `json:"priority"`
	Title            string    `json:"title"`
	Body             string    `json:"body,omitempty"`
	CreatedAt        int64     `json:"created_at"`
	LastFailureError string    `json:"last_failure_error,omitempty"`
	Comments         []Comment `json:"comments,omitempty"`
}

// ContainerStatus summarizes one Docker container on the Hub VPS.
type ContainerStatus struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Status string `json:"status"`
}

// ValidateDefectID rejects identifiers that cannot safely appear in the read-only SQLite query.
func ValidateDefectID(id string) error {
	if !defectIDRE.MatchString(strings.TrimSpace(id)) {
		return fmt.Errorf("invalid defect id %q (expected 2-64 chars of [A-Za-z0-9_-])", id)
	}
	return nil
}

// FetchDefects reads defect cards directly from the Hub Docker volume (read-only SQLite),
// so it keeps working even when aitown-hermes is stopped or unhealthy.
func FetchDefects(ctx context.Context, client *sshx.Client, includeClosed bool) ([]Defect, error) {
	if client == nil {
		return nil, fmt.Errorf("SSH client is required")
	}
	where := "WHERE status NOT IN ('done','archived')"
	if includeClosed {
		where = ""
	}
	// Output empty JSON array when the factory board DB does not exist yet.
	cmd := fmt.Sprintf(
		`MP=$(sudo -n docker volume inspect %s --format '{{.Mountpoint}}' 2>/dev/null || true); `+
			`DB="$MP/%s"; `+
			`if [ -z "$MP" ] || ! sudo -n test -f "$DB"; then echo '[]'; exit 0; fi; `+
			`sudo -n sqlite3 -json "file:$DB?mode=ro" "SELECT id, status, priority, title, COALESCE(body,'') AS body, created_at, COALESCE(last_failure_error,'') AS last_failure_error FROM tasks %s ORDER BY priority ASC, created_at DESC LIMIT 100;"`,
		FactoryVolume, FactoryKanbanRelPath, where,
	)
	out, err := client.Run(ctx, sshx.TargetHub, cmd)
	if err != nil {
		return nil, fmt.Errorf("query hub factory defects: %w", err)
	}
	return parseDefectsJSON(out)
}

// FetchDefect reads one defect card and its latest 10 comments from the Hub factory Kanban DB.
func FetchDefect(ctx context.Context, client *sshx.Client, defectID string) (Defect, error) {
	id := strings.TrimSpace(defectID)
	if err := ValidateDefectID(id); err != nil {
		return Defect{}, err
	}
	if client == nil {
		return Defect{}, fmt.Errorf("SSH client is required")
	}
	cmd := fmt.Sprintf(
		`MP=$(sudo -n docker volume inspect %s --format '{{.Mountpoint}}'); `+
			`DB="$MP/%s"; `+
			`sudo -n test -f "$DB" || { echo "MISSING_DB"; exit 0; }; `+
			`TASKS=$(sudo -n sqlite3 -json "file:$DB?mode=ro" "SELECT id, status, priority, title, COALESCE(body,'') AS body, created_at, COALESCE(last_failure_error,'') AS last_failure_error FROM tasks WHERE id='%s' LIMIT 1;"); `+
			`COMMENTS=$(sudo -n sqlite3 -json "file:$DB?mode=ro" "SELECT author, body, created_at FROM (SELECT id, author, body, created_at FROM task_comments WHERE task_id='%s' ORDER BY created_at DESC, id DESC LIMIT 10) ORDER BY created_at ASC, id ASC;"); `+
			`printf '%%s\n---COMMENTS---\n%%s\n' "${TASKS:-[]}" "${COMMENTS:-[]}"`,
		FactoryVolume, FactoryKanbanRelPath, id, id,
	)
	out, err := client.Run(ctx, sshx.TargetHub, cmd)
	if err != nil {
		return Defect{}, fmt.Errorf("query hub defect %s: %w", id, err)
	}
	return parseSingleDefectOutput(id, out)
}

// FetchHubContainers returns the state of every Docker container on the Hub VPS.
func FetchHubContainers(ctx context.Context, client *sshx.Client) ([]ContainerStatus, error) {
	if client == nil {
		return nil, fmt.Errorf("SSH client is required")
	}
	out, err := client.Run(ctx, sshx.TargetHub, `sudo -n docker ps -a --format '{{.Names}}\t{{.State}}\t{{.Status}}' | sort`)
	if err != nil {
		return nil, fmt.Errorf("inspect hub containers: %w", err)
	}
	return parseContainersTSV(out), nil
}

// FetchHubLogs returns redacted trailing logs for one managed `aitown-*` Hub container over SSH.
func FetchHubLogs(ctx context.Context, client *sshx.Client, container string, tail int) (string, error) {
	if client == nil {
		return "", fmt.Errorf("SSH client is required")
	}
	name := strings.TrimSpace(container)
	if err := ValidateContainerName(name); err != nil {
		return "", err
	}
	lines, err := ValidateLogLines(tail)
	if err != nil {
		return "", err
	}
	cmd := fmt.Sprintf(
		`if sudo -n test -x /usr/local/sbin/aitown-hk-inspect; then sudo -n /usr/local/sbin/aitown-hk-inspect logs %s %d; else sudo -n docker logs --tail %d %s 2>&1; fi`,
		name, lines, lines, name,
	)
	out, err := client.Run(ctx, sshx.TargetHub, cmd)
	if err != nil {
		return "", fmt.Errorf("fetch hub logs for %s: %w", name, err)
	}
	return Redact(out), nil
}

func parseDefectsJSON(raw string) ([]Defect, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" {
		return []Defect{}, nil
	}
	var defs []Defect
	if err := json.Unmarshal([]byte(trimmed), &defs); err != nil {
		return nil, fmt.Errorf("parse defects JSON: %w", err)
	}
	if defs == nil {
		defs = []Defect{}
	}
	return defs, nil
}

func parseSingleDefectOutput(id, raw string) (Defect, error) {
	if strings.TrimSpace(raw) == "MISSING_DB" {
		return Defect{}, fmt.Errorf("factory Kanban database not found on Hub")
	}
	taskPart, commentPart, _ := strings.Cut(raw, "\n---COMMENTS---\n")
	defs, err := parseDefectsJSON(taskPart)
	if err != nil {
		return Defect{}, err
	}
	if len(defs) == 0 {
		return Defect{}, fmt.Errorf("defect %q not found on Hub factory board", id)
	}
	d := defs[0]
	cTrim := strings.TrimSpace(commentPart)
	if cTrim != "" && cTrim != "[]" {
		var comments []Comment
		if err := json.Unmarshal([]byte(cTrim), &comments); err != nil {
			return Defect{}, fmt.Errorf("parse comments JSON for %s: %w", id, err)
		}
		d.Comments = comments
	}
	return d, nil
}

func parseContainersTSV(raw string) []ContainerStatus {
	var out []ContainerStatus
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		out = append(out, ContainerStatus{
			Name:   strings.TrimSpace(parts[0]),
			State:  strings.TrimSpace(parts[1]),
			Status: strings.TrimSpace(parts[2]),
		})
	}
	return out
}
