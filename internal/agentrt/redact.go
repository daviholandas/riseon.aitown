package agentrt

import (
	"regexp"
	"strings"
)

const traceRedacted = "[REDACTED]"

var (
	tracePEMRE        = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*(?:PRIVATE KEY|CERTIFICATE|RSA|EC|OPENSSH)-----[\s\S]*?(?:-----END [A-Z0-9 ]*(?:PRIVATE KEY|CERTIFICATE|RSA|EC|OPENSSH)-----|$)`)
	traceURLCredsRE   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)[^@\s/]+(@)`)
	traceJSONKVRE     = regexp.MustCompile(`(?i)("(?:[A-Za-z0-9_-]*(?:api_?key|auth_?token|access_?token|refresh_?token|client_?secret|private_?key|secret|password|passwd|token|x-api-key|x-auth-token))"\s*:\s*)"(?:\\.|[^"\\])*"`)
	traceAuthHeaderRE = regexp.MustCompile(`(?i)((?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:bearer|basic|token|digest)\s+)[^\s"',;}\]]+`)
	traceHeaderKeyRE  = regexp.MustCompile(`(?i)(x-(?:api-key|auth-token|access-token|anthropic-api-key)\s*[:=]\s*["']?)[^\s"',;}\]()]+`)
	traceBearerRE     = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{16,}`)
	traceEnvKVRE      = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9])([A-Za-z0-9_-]*(?:_|-|\b)(?:key|token|secret|password|passwd)["']?\s*[:=]\s*)(?:"[^"\n]*"|'[^'\n]*'|[^\s"',;}\]()]+)`)
	traceJWTRE        = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`)
	traceKnownTokRE   = regexp.MustCompile(`\b(?:sk-ant-[A-Za-z0-9_-]{12,}|sk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{10,}|ya29\.[A-Za-z0-9_.-]{20,}|1//0[A-Za-z0-9_-]{30,}|AIza[0-9A-Za-z_-]{30,}|hf_[A-Za-z0-9]{20,}|glpat-[A-Za-z0-9_-]{20,}|npm_[A-Za-z0-9]{20,}|\d{8,12}:AA[A-Za-z0-9_-]{25,})`)
)

func redactTraceSecrets(text string) string {
	if text == "" {
		return ""
	}
	out := tracePEMRE.ReplaceAllString(text, traceRedacted)
	out = traceURLCredsRE.ReplaceAllString(out, "${1}"+traceRedacted+"${2}")
	out = traceJSONKVRE.ReplaceAllString(out, `${1}"`+traceRedacted+`"`)
	out = traceAuthHeaderRE.ReplaceAllString(out, "${1}"+traceRedacted)
	out = traceHeaderKeyRE.ReplaceAllString(out, "${1}"+traceRedacted)
	out = traceBearerRE.ReplaceAllString(out, "${1}"+traceRedacted)
	out = traceEnvKVRE.ReplaceAllStringFunc(out, func(m string) string {
		sub := traceEnvKVRE.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		val := strings.Trim(m[len(sub[1])+len(sub[2]):], `"'`)
		// The value matcher stops before the closing bracket; leave an
		// already-redacted marker intact on repeated sanitization.
		if val == traceRedacted || val == strings.TrimSuffix(traceRedacted, "]") {
			return m
		}
		return sub[1] + sub[2] + traceRedacted
	})
	out = traceJWTRE.ReplaceAllString(out, traceRedacted)
	out = traceKnownTokRE.ReplaceAllString(out, traceRedacted)
	return out
}
