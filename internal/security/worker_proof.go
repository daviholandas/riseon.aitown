package security

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

//go:embed worker_proof.sh
var proofScript string

// ProveWorker creates a short-lived, credential-free sandbox on the approved
// Hub. Keep this mutating release proof separate from read-only AuditRuntime.
func ProveWorker(ctx context.Context, client *sshx.Client) error {
	if client == nil {
		return errors.New("worker proof requires SSH")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	task := "proof-" + strings.ToLower(rand.Text())
	script := strings.Replace(proofScript, "__WORKER_GUARD__", workerGuard, 1)
	out, err := client.RunWithInput(ctx, sshx.TargetHub, strings.NewReader(script), "bash -s -- "+task)
	if err != nil || strings.TrimSpace(out) != "verified" {
		// Never include remote output or SSH diagnostics in a release report.
		return errors.New("worker isolation or cleanup unverified for " + task)
	}
	return nil
}
