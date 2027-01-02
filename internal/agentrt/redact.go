package agentrt

import "github.com/daviholandas/riseon.aitown/internal/redact"

const traceRedacted = redact.Marker

func redactTraceSecrets(text string) string { return redact.Secrets(text) }
