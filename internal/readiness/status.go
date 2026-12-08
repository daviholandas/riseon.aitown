package readiness

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// FormatTable renders a clean ASCII status table using stdlib text/tabwriter (zero TUI bloat).
func FormatTable(rep Report) string {
	var buf bytes.Buffer
	w := tabwriter.NewWriter(&buf, 2, 4, 2, ' ', 0)
	state := "HEALTHY"
	if !rep.Healthy {
		state = "DEGRADED"
	}
	fmt.Fprintf(&buf, "AI Town Status [%s] (%s)\n\n", state, rep.Timestamp)
	fmt.Fprintln(w, "TARGET\tCHECK\tCRITICAL\tSTATUS\tDETAIL")
	for _, p := range rep.Probes {
		st := "PASS"
		if !p.OK {
			st = "FAIL"
		}
		fmt.Fprintf(w, "%s\t%s\t%t\t%s\t%s\n", p.Target, p.Name, p.Critical, st, p.Detail)
	}
	_ = w.Flush()
	return buf.String()
}

// Watch polls Doctor periodically until ctx is cancelled.
func Watch(ctx context.Context, client *sshx.Client, target string, interval time.Duration, out io.Writer, onTick func(Report)) error {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	emit := func() {
		rep := Doctor(ctx, client, target)
		if onTick != nil {
			onTick(rep)
			return
		}
		if out != nil {
			_, _ = io.WriteString(out, "\033[H\033[2J"+FormatTable(rep))
		}
	}
	emit()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			emit()
		}
	}
}
