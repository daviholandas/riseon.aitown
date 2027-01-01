package acp

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// RunName returns the name of the state of one run inside the directory of a CLI. Two runs of the
// same CLI in one container never share it, and it carries a hash of the exact run id, so two ids
// that cut to the same characters still never collide. The result matches [a-z0-9][a-z0-9._-]{0,63}, which
// is safe as the name of a directory.
func RunName(runID string) string {
	var b strings.Builder
	b.WriteString("run-")
	for _, r := range strings.ToLower(runID) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	name := strings.TrimRight(b.String(), "-_")
	if len(name) > 50 {
		name = name[:50]
	}
	sum := sha256.Sum256([]byte(runID))
	return name + "-" + hex.EncodeToString(sum[:4])
}
